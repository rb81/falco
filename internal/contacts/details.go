// This file holds the store operations on contact details: touching an address
// seen by a plugin, lookups, approval status, labels, adding and deleting.

package contacts

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"falco/internal/mailindex"
)

// Touch returns the detail for an address, creating a person and a detail when
// the address is new. A new detail is pending, so nobody can be messaged until
// the user says so, except details the user adds themselves, which are
// approved. The plugin is recorded as a source of the detail. An existing
// status is never changed, and an existing person is only renamed when its
// name was just the address.
func (s *Store) Touch(ctx context.Context, pluginID, instanceID, typ, identifier, name, source string) (Detail, bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Detail{}, false, err
	}
	defer tx.Rollback()
	d, created, err := s.TouchTx(ctx, tx, pluginID, instanceID, typ, identifier, name, source)
	if err != nil {
		return Detail{}, false, err
	}
	return d, created, tx.Commit()
}

// TouchTx records that a plugin used an address using the caller's transaction.
// New details are pending, existing status is unchanged, and the plugin source
// is added atomically with the caller's work.
func (s *Store) TouchTx(ctx context.Context, tx *sql.Tx, pluginID, instanceID, typ, identifier, name, source string) (Detail, bool, error) {
	name = CleanName(name)
	d, err := scanDetail(tx.QueryRowContext(ctx, `SELECT `+detailCols+` FROM contact_details WHERE identifier_type = ? AND identifier = ?`, typ, identifier))
	created := false
	switch {
	case errors.Is(err, ErrNotFound):
		var people int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM people`).Scan(&people); err != nil {
			return Detail{}, false, err
		}
		if people >= MaxPeople {
			return Detail{}, false, fmt.Errorf("%w: the contact book is full", ErrLimit)
		}
		if name == "" {
			name = identifier
		}
		status := Pending
		if source == SourceUser {
			status = Approved
		}
		ts := now()
		res, err := tx.ExecContext(ctx, `INSERT INTO people(name, created_at, updated_at) VALUES (?, ?, ?)`, name, ts, ts)
		if err != nil {
			return Detail{}, false, err
		}
		pid, _ := res.LastInsertId()
		res, err = tx.ExecContext(ctx, `INSERT INTO contact_details(person_id, identifier_type, identifier, status, source, instance_id, plugin_ids_json, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`, pid, typ, identifier, status, source, instanceID, pluginsJSON(withPlugin(nil, pluginID)), ts, ts)
		if err != nil {
			return Detail{}, false, err
		}
		id, _ := res.LastInsertId()
		if d, err = scanDetail(tx.QueryRowContext(ctx, `SELECT `+detailCols+` FROM contact_details WHERE id = ?`, id)); err != nil {
			return Detail{}, false, err
		}
		created = true
	case err != nil:
		return Detail{}, false, err
	default:
		if plugins := withPlugin(d.PluginIDs, pluginID); len(plugins) != len(d.PluginIDs) {
			if _, err := tx.ExecContext(ctx, `UPDATE contact_details SET plugin_ids_json = ?, updated_at = ? WHERE id = ?`, pluginsJSON(plugins), now(), d.ID); err != nil {
				return Detail{}, false, err
			}
			d.PluginIDs = plugins
		}
		if name != "" {
			if _, err := tx.ExecContext(ctx, `UPDATE people SET name = ?, updated_at = ? WHERE id = ? AND name = ?`, name, now(), d.PersonID, d.Identifier); err != nil {
				return Detail{}, false, err
			}
		}
	}
	return d, created, nil
}

// FindDetail loads a detail by its address, or returns ErrNotFound.
func (s *Store) FindDetail(ctx context.Context, typ, identifier string) (Detail, error) {
	return scanDetail(s.db.QueryRowContext(ctx, `SELECT `+detailCols+` FROM contact_details WHERE identifier_type = ? AND identifier = ?`, typ, identifier))
}

// GetDetail loads one detail.
func (s *Store) GetDetail(ctx context.Context, id int64) (Detail, error) {
	return scanDetail(s.db.QueryRowContext(ctx, `SELECT `+detailCols+` FROM contact_details WHERE id = ?`, id))
}

// ListDetails returns details, newest first. An empty pluginID means all
// plugins, otherwise only details that plugin created or used; an empty status
// means every status.
func (s *Store) ListDetails(ctx context.Context, pluginID, status string, limit int) ([]Detail, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+detailCols+` FROM contact_details
		WHERE (? = '' OR EXISTS (SELECT 1 FROM json_each(plugin_ids_json) WHERE value = ?)) AND (? = '' OR status = ?)
		ORDER BY id DESC LIMIT ?`, pluginID, pluginID, status, status, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Detail{}
	for rows.Next() {
		d, err := scanDetail(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// CountPendingInbound counts the unapproved details an account made by
// receiving mail.
func (s *Store) CountPendingInbound(ctx context.Context, instanceID string) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM contact_details WHERE instance_id = ? AND status = 'pending' AND source = 'inbound'`, instanceID).Scan(&n)
	return n, err
}

// SetDetail changes a detail's status and approver flag. Only the user does
// this (through the web interface); no agent tool reaches it. A detail that is
// not approved cannot be an approver.
func (s *Store) SetDetail(ctx context.Context, id int64, status string, approver bool) error {
	if status != Pending && status != Approved && status != Blocked {
		return fmt.Errorf("%w: status must be pending, approved or blocked", ErrInvalid)
	}
	if status != Approved {
		approver = false
	}
	flag := 0
	if approver {
		flag = 1
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var previous, typ, ident string
	if err := tx.QueryRowContext(ctx, `SELECT status, identifier_type, identifier FROM contact_details WHERE id = ?`, id).Scan(&previous, &typ, &ident); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}
	res, err := tx.ExecContext(ctx, `UPDATE contact_details SET status = ?, is_approver = ?, updated_at = ? WHERE id = ?`, status, flag, now(), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	// Blocking a sender removes their mail from the search index at once.
	if status == Blocked {
		if err := mailindex.PurgeSenderTx(ctx, tx, typ, ident); err != nil {
			return err
		}
	} else if previous == Blocked {
		if err := mailindex.RestoreSenderTx(ctx, tx, typ, ident); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if status == Approved {
		s.notifyApproved(typ, ident)
	}
	return nil
}

// SetLabel changes the label of a detail, such as "work" or "personal".
func (s *Store) SetLabel(ctx context.Context, id int64, label string) error {
	label, err := checkText("label", label, MaxLabel, false, false)
	if err != nil {
		return err
	}
	res, err := s.db.ExecContext(ctx, `UPDATE contact_details SET label = ?, updated_at = ? WHERE id = ?`, label, now(), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// DeleteDetail removes one detail. Logged messages keep their copy of the
// address. The person stays, even with no details left.
func (s *Store) DeleteDetail(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM contact_details WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// DetailInput describes a detail to add to a person.
type DetailInput struct {
	Type       string
	Identifier string // already normalised by NormalizeIdentifier
	Label      string
	Source     string
	PluginID   string
	InstanceID string
}

// AddDetail adds a detail to a person. The detail is approved when the user
// adds it and pending otherwise. An address that already exists, on this or any
// other person, is a conflict.
func (s *Store) AddDetail(ctx context.Context, personID int64, in DetailInput) (Detail, error) {
	label, err := checkText("label", in.Label, MaxLabel, false, false)
	if err != nil {
		return Detail{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Detail{}, err
	}
	defer tx.Rollback()
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM people WHERE id = ?`, personID).Scan(&n); err != nil {
		return Detail{}, err
	}
	if n == 0 {
		return Detail{}, ErrNotFound
	}
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM contact_details WHERE person_id = ?`, personID).Scan(&n); err != nil {
		return Detail{}, err
	}
	if n >= MaxDetailsPerPerson {
		return Detail{}, fmt.Errorf("%w: a person can have at most %d contact details", ErrLimit, MaxDetailsPerPerson)
	}
	status := Pending
	switch in.Source {
	case SourceUser:
		status = Approved
	case SourceAgent:
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM contact_details WHERE status = 'pending' AND source = 'agent'`).Scan(&n); err != nil {
			return Detail{}, err
		}
		if n >= MaxAgentPending {
			return Detail{}, fmt.Errorf("%w: too many contact details are waiting for the user's approval", ErrLimit)
		}
	}
	ts := now()
	res, err := tx.ExecContext(ctx, `INSERT INTO contact_details(person_id, identifier_type, identifier, label, status, source, instance_id, plugin_ids_json, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, personID, in.Type, in.Identifier, label, status, in.Source, in.InstanceID, pluginsJSON(withPlugin(nil, in.PluginID)), ts, ts)
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return Detail{}, ErrConflict
		}
		return Detail{}, err
	}
	id, _ := res.LastInsertId()
	d, err := scanDetail(tx.QueryRowContext(ctx, `SELECT `+detailCols+` FROM contact_details WHERE id = ?`, id))
	if err != nil {
		return Detail{}, err
	}
	if err := tx.Commit(); err != nil {
		return Detail{}, err
	}
	if d.Status == Approved {
		s.notifyApproved(d.IdentifierType, d.Identifier)
	}
	return d, nil
}
