// This file holds the grant and request store of the reading adapter: which
// addresses an instance may read (grants), and which addresses wait for the
// owner's decision (requests). Grants are per instance and go away with it
// (the tables reference plugin_instances ON DELETE CASCADE), so removing a
// reading account removes everything it was allowed to read.
package reading

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"falco/internal/approvals"
)

// Grant scopes.
const (
	// ScopeHost allows any page on one scheme://host:port.
	ScopeHost = "host"
	// ScopePage allows one exact address, query string included.
	ScopePage = "page"
)

// Request statuses.
const (
	StatusPending  = "pending"
	StatusApproved = "approved"
	StatusRejected = "rejected"
)

// Grant is one approved address or site for one instance.
type Grant struct {
	Scope     string `json:"scope"`
	Scheme    string `json:"scheme"`
	Host      string `json:"host"`
	Port      uint16 `json:"port"`
	Path      string `json:"path"`
	Query     string `json:"query"`
	CreatedAt string `json:"created_at"`
}

// URL renders the grant as an address: a host grant shows its root, a page
// grant its exact address.
func (g Grant) URL() string {
	u := canonicalURL{Scheme: g.Scheme, Host: g.Host, Port: g.Port, Path: g.Path, Query: g.Query}
	if g.Scope == ScopeHost {
		u.Path, u.Query = "", ""
	}
	return u.String()
}

// Request is one address waiting for (or decided by) the owner.
type Request struct {
	ID         int64  `json:"id"`
	InstanceID string `json:"instance_id"`
	URL        string `json:"url"`
	Scheme     string `json:"scheme"`
	Host       string `json:"host"`
	Port       uint16 `json:"port"`
	Path       string `json:"path"`
	Query      string `json:"query"`
	Status     string `json:"status"`
	CreatedAt  string `json:"created_at"`
	DecidedAt  string `json:"decided_at"`
}

// checkGrant returns the grant that covers u, if any: an exact page grant
// first, then a host grant for the same scheme, host and port.
func (c *Client) checkGrant(ctx context.Context, instanceID string, u canonicalURL) (Grant, bool, error) {
	if c.opts.DB == nil {
		return Grant{}, false, errors.New("reading: no database configured")
	}
	var g Grant
	err := c.opts.DB.QueryRowContext(ctx, `SELECT scope, scheme, host, port, path, query, created_at FROM reading_grants
		WHERE instance_id = ? AND scope = 'page' AND scheme = ? AND host = ? AND port = ? AND path = ? AND query = ?`,
		instanceID, u.Scheme, u.Host, u.Port, u.Path, u.Query).
		Scan(&g.Scope, &g.Scheme, &g.Host, &g.Port, &g.Path, &g.Query, &g.CreatedAt)
	if err == nil {
		return g, true, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return Grant{}, false, fmt.Errorf("reading: check page grant: %w", err)
	}
	err = c.opts.DB.QueryRowContext(ctx, `SELECT scope, scheme, host, port, path, query, created_at FROM reading_grants
		WHERE instance_id = ? AND scope = 'host' AND scheme = ? AND host = ? AND port = ?`,
		instanceID, u.Scheme, u.Host, u.Port).
		Scan(&g.Scope, &g.Scheme, &g.Host, &g.Port, &g.Path, &g.Query, &g.CreatedAt)
	if err == nil {
		return g, true, nil
	}
	if errors.Is(err, sql.ErrNoRows) {
		return Grant{}, false, nil
	}
	return Grant{}, false, fmt.Errorf("reading: check host grant: %w", err)
}

// addGrant stores one grant; an identical grant already present is kept.
func (c *Client) addGrant(ctx context.Context, instanceID string, g Grant) error {
	if c.opts.DB == nil {
		return errors.New("reading: no database configured")
	}
	if g.CreatedAt == "" {
		g.CreatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	}
	_, err := c.opts.DB.ExecContext(ctx, `INSERT INTO reading_grants(instance_id, scope, scheme, host, port, path, query, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT DO NOTHING`,
		instanceID, g.Scope, g.Scheme, g.Host, g.Port, g.Path, g.Query, g.CreatedAt)
	if err != nil {
		return fmt.Errorf("reading: save grant: %w", err)
	}
	return nil
}

// ListGrants returns an instance's grants, oldest first.
func (c *Client) ListGrants(ctx context.Context, instanceID string) ([]Grant, error) {
	if c.opts.DB == nil {
		return nil, errors.New("reading: no database configured")
	}
	rows, err := c.opts.DB.QueryContext(ctx, `SELECT scope, scheme, host, port, path, query, created_at FROM reading_grants
		WHERE instance_id = ? ORDER BY created_at, host, path`, instanceID)
	if err != nil {
		return nil, fmt.Errorf("reading: list grants: %w", err)
	}
	defer rows.Close()
	out := []Grant{}
	for rows.Next() {
		var g Grant
		if err := rows.Scan(&g.Scope, &g.Scheme, &g.Host, &g.Port, &g.Path, &g.Query, &g.CreatedAt); err != nil {
			return nil, fmt.Errorf("reading: read grant: %w", err)
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

// RevokeGrant removes one exact grant.
func (c *Client) RevokeGrant(ctx context.Context, instanceID string, g Grant) error {
	if c.opts.DB == nil {
		return errors.New("reading: no database configured")
	}
	res, err := c.opts.DB.ExecContext(ctx, `DELETE FROM reading_grants
		WHERE instance_id = ? AND scope = ? AND scheme = ? AND host = ? AND port = ? AND path = ? AND query = ?`,
		instanceID, g.Scope, g.Scheme, g.Host, g.Port, g.Path, g.Query)
	if err != nil {
		return fmt.Errorf("reading: revoke grant: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// requestApproval records that reading u was asked for, returning the pending
// request (an existing one for the same address is reused, so asking twice
// never stacks up duplicates).
func (c *Client) requestApproval(ctx context.Context, instanceID string, u canonicalURL) (Request, error) {
	if c.opts.DB == nil {
		return Request{}, errors.New("reading: no database configured")
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err := c.opts.DB.ExecContext(ctx, `INSERT INTO reading_requests(instance_id, url, scheme, host, port, path, query, status, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, 'pending', ?) ON CONFLICT DO NOTHING`,
		instanceID, u.String(), u.Scheme, u.Host, u.Port, u.Path, u.Query, now)
	if err != nil {
		return Request{}, fmt.Errorf("reading: save request: %w", err)
	}
	var r Request
	err = c.opts.DB.QueryRowContext(ctx, `SELECT id, instance_id, url, scheme, host, port, path, query, status, created_at, decided_at
		FROM reading_requests WHERE instance_id = ? AND url = ? AND status = 'pending'`, instanceID, u.String()).
		Scan(&r.ID, &r.InstanceID, &r.URL, &r.Scheme, &r.Host, &r.Port, &r.Path, &r.Query, &r.Status, &r.CreatedAt, &r.DecidedAt)
	if err != nil {
		return Request{}, fmt.Errorf("reading: read request: %w", err)
	}
	return r, nil
}

// PendingRequests lists every undecided request, oldest first.
func (c *Client) PendingRequests(ctx context.Context) ([]Request, error) {
	if c.opts.DB == nil {
		return nil, errors.New("reading: no database configured")
	}
	rows, err := c.opts.DB.QueryContext(ctx, `SELECT id, instance_id, url, scheme, host, port, path, query, status, created_at, decided_at
		FROM reading_requests WHERE status = 'pending' ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("reading: list requests: %w", err)
	}
	defer rows.Close()
	out := []Request{}
	for rows.Next() {
		var r Request
		if err := rows.Scan(&r.ID, &r.InstanceID, &r.URL, &r.Scheme, &r.Host, &r.Port, &r.Path, &r.Query, &r.Status, &r.CreatedAt, &r.DecidedAt); err != nil {
			return nil, fmt.Errorf("reading: read request: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// DecideRequest settles one pending request. Approving writes the grant (host
// scope for the whole site, page scope for the exact address) and marks the
// request approved; rejecting marks it rejected. Either way an immutable
// receipt is written in the same transaction.
func (c *Client) DecideRequest(ctx context.Context, id int64, decision, scope string) (Request, error) {
	if c.opts.DB == nil {
		return Request{}, errors.New("reading: no database configured")
	}
	if decision != StatusApproved && decision != StatusRejected {
		return Request{}, fmt.Errorf("%w: decision must be approved or rejected", ErrInvalidArguments)
	}
	if decision == StatusApproved && scope != ScopeHost && scope != ScopePage {
		return Request{}, fmt.Errorf("%w: scope must be host or page", ErrInvalidArguments)
	}
	tx, err := c.opts.DB.BeginTx(ctx, nil)
	if err != nil {
		return Request{}, fmt.Errorf("reading: begin decision: %w", err)
	}
	defer tx.Rollback()
	var r Request
	err = tx.QueryRowContext(ctx, `SELECT id, instance_id, url, scheme, host, port, path, query, status, created_at, decided_at
		FROM reading_requests WHERE id = ?`, id).
		Scan(&r.ID, &r.InstanceID, &r.URL, &r.Scheme, &r.Host, &r.Port, &r.Path, &r.Query, &r.Status, &r.CreatedAt, &r.DecidedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Request{}, ErrNotFound
	}
	if err != nil {
		return Request{}, fmt.Errorf("reading: read request: %w", err)
	}
	if r.Status != StatusPending {
		return Request{}, fmt.Errorf("%w: request %d was already decided", ErrConflict, id)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	summary := "Read " + r.URL
	if decision == StatusApproved && scope == ScopeHost {
		summary = "Read any page on " + (&canonicalURL{Scheme: r.Scheme, Host: r.Host, Port: r.Port}).hostKey()
	}
	if decision == StatusApproved {
		g := Grant{Scope: scope, Scheme: r.Scheme, Host: r.Host, Port: r.Port, CreatedAt: now}
		if scope == ScopePage {
			g.Path, g.Query = r.Path, r.Query
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO reading_grants(instance_id, scope, scheme, host, port, path, query, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT DO NOTHING`,
			r.InstanceID, g.Scope, g.Scheme, g.Host, g.Port, g.Path, g.Query, g.CreatedAt); err != nil {
			return Request{}, fmt.Errorf("reading: save grant: %w", err)
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE reading_requests SET status = ?, decided_at = ? WHERE id = ? AND status = 'pending'`,
		decision, now, id); err != nil {
		return Request{}, fmt.Errorf("reading: decide request: %w", err)
	}
	if err := approvals.Record(ctx, tx, approvals.Receipt{
		Kind:        approvals.KindReading,
		Source:      fmt.Sprintf("reading_requests:%d", r.ID),
		Summary:     summary,
		RequestedBy: "agent",
		Decision:    decision,
		DecidedAt:   now,
	}); err != nil {
		return Request{}, err
	}
	if err := tx.Commit(); err != nil {
		return Request{}, fmt.Errorf("reading: commit decision: %w", err)
	}
	// Wake any fetch waiting on this request so an approved address is
	// fetched at once and the agent's process continues, like a released
	// held message.
	c.notifyDecision(r.ID, decision)
	r.Status, r.DecidedAt = decision, now
	return r, nil
}
