// Package mailindex keeps received mail in the content store so it can be
// searched by keyword and by meaning.
//
// One rule decides everything here: a message is indexed only while it is
// ACCEPTED, meaning it is inbound, in status "received" (it passed the
// guardian and the sender checks, or the user released it), not in the Trash
// (deleted_at is null — trashed mail leaves the agent's sight until it is
// restored), its account still exists and its sender is not blocked. Sync
// makes the index match that rule for one message and is called in the same
// transaction as every status change, so a rejected, quarantined or trashed
// message never has text in the index, not even for a moment. Only sender,
// subject and body text are indexed; attachments are not.
//
// The package reads the message table directly and knows no plugin: it works
// on instance ids and message numbers. See docs/mail-search.md.
package mailindex

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"falco/internal/content"
)

// Kind is the content kind of an indexed message.
const Kind = "mail"

// ReceivedSQL defines agent-readable received mail against message alias "m".
// Direct readers and indexing share it so blocking and the Trash apply to
// every path: a trashed message (deleted_at set) is invisible to the agent
// until it is restored, while an archived message stays visible.
const ReceivedSQL = `m.direction = 'in' AND m.status = 'received' AND m.deleted_at IS NULL
	AND NOT EXISTS (SELECT 1 FROM contact_details d
		WHERE d.status = 'blocked'
		AND d.identifier_type = json_extract(m.recipients_json, '$[0].identifier_type')
		AND d.identifier = json_extract(m.recipients_json, '$[0].identifier'))`

// acceptedSQL also excludes deleted accounts from the search index.
const acceptedSQL = ReceivedSQL + `
	AND EXISTS (SELECT 1 FROM plugin_instances p WHERE p.id = m.instance_id)`

// Ref is the content ref of a message: its account and its number.
func Ref(instance string, id int64) string { return instance + "/" + strconv.FormatInt(id, 10) }

// RefPrefix is the start of every ref an account owns, for scoping searches.
func RefPrefix(instance string) string { return instance + "/" }

// ParseRef splits a ref made by Ref.
func ParseRef(ref string) (instance string, id int64, ok bool) {
	i := strings.LastIndexByte(ref, '/')
	if i < 1 {
		return "", 0, false
	}
	id, err := strconv.ParseInt(ref[i+1:], 10, 64)
	return ref[:i], id, err == nil && id > 0
}

// refRange is the half-open ref range of one account ("/" is followed by "0").
func refRange(instance string) (string, string) { return instance + "/", instance + "0" }

// dbtx is what the purge helpers need; *sql.DB and *sql.Tx both fit.
type dbtx interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// SyncTx makes the index of one message match its row, inside the caller's
// transaction: an accepted message is (re)indexed, anything else is removed.
// It reports whether the message is now indexed.
func SyncTx(ctx context.Context, tx *sql.Tx, id int64) (bool, error) {
	var instance, recipients, subject, body string
	var accepted bool
	err := tx.QueryRowContext(ctx, `SELECT m.instance_id, m.recipients_json, m.subject, m.body, `+acceptedSQL+`
		FROM channel_messages m WHERE m.id = ?`, id).Scan(&instance, &recipients, &subject, &body, &accepted)
	if err == sql.ErrNoRows {
		// The row is gone; nothing can say which account it was, so remove by number.
		_, err = tx.ExecContext(ctx, `DELETE FROM content_items WHERE kind = ? AND ref LIKE ?`, Kind, "%/"+strconv.FormatInt(id, 10))
		return false, wrap(err)
	}
	if err != nil {
		return false, wrap(err)
	}
	ref := Ref(instance, id)
	if !accepted {
		_, err := tx.ExecContext(ctx, `DELETE FROM content_items WHERE kind = ? AND ref = ?`, Kind, ref)
		return false, wrap(err)
	}
	if _, err := content.SaveTx(ctx, tx, content.Item{Kind: Kind, Ref: ref, Title: shorten(subject, 200)}, strings.ToValidUTF8(text(recipients, subject, body), ""), content.Options{}); err != nil {
		return false, fmt.Errorf("index message: %w", err)
	}
	return true, nil
}

// shorten cuts s to at most n bytes without splitting a character.
func shorten(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "")
}

// text is what gets indexed: sender, subject and body, nothing else.
func text(recipientsJSON, subject, body string) string {
	var rs []struct {
		Name       string `json:"name"`
		Identifier string `json:"identifier"`
	}
	from := ""
	if json.Unmarshal([]byte(recipientsJSON), &rs) == nil && len(rs) > 0 {
		from = strings.TrimSpace(rs[0].Name + " <" + rs[0].Identifier + ">")
	}
	return "From: " + from + "\nSubject: " + subject + "\n\n" + body
}

// PurgeInstanceTx removes every indexed message of an account (the account was
// deleted). The messages themselves stay in the log.
func PurgeInstanceTx(ctx context.Context, tx dbtx, instance string) error {
	from, to := refRange(instance)
	_, err := tx.ExecContext(ctx, `DELETE FROM content_items WHERE kind = ? AND ref >= ? AND ref < ?`, Kind, from, to)
	return wrap(err)
}

// PurgeSenderTx removes the indexed messages of one sender (the sender was
// blocked), whichever account received them.
func PurgeSenderTx(ctx context.Context, tx dbtx, identifierType, identifier string) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM content_items WHERE kind = ? AND ref IN (
		SELECT m.instance_id || '/' || m.id FROM channel_messages m WHERE m.direction = 'in'
		AND json_extract(m.recipients_json, '$[0].identifier_type') = ? AND json_extract(m.recipients_json, '$[0].identifier') = ?)`,
		Kind, identifierType, identifier)
	return wrap(err)
}

// RestoreSenderTx reindexes accepted historical mail when a sender is unblocked.
// The status change and restored text commit together; held mail stays excluded.
func RestoreSenderTx(ctx context.Context, tx *sql.Tx, identifierType, identifier string) error {
	rows, err := tx.QueryContext(ctx, `SELECT m.id FROM channel_messages m WHERE `+acceptedSQL+`
		AND json_extract(m.recipients_json, '$[0].identifier_type') = ?
		AND json_extract(m.recipients_json, '$[0].identifier') = ?`, identifierType, identifier)
	if err != nil {
		return wrap(err)
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return wrap(err)
		}
		ids = append(ids, id)
	}
	err = rows.Err()
	closeErr := rows.Close()
	if err != nil {
		return wrap(err)
	}
	if closeErr != nil {
		return wrap(closeErr)
	}
	for _, id := range ids {
		if _, err := SyncTx(ctx, tx, id); err != nil {
			return err
		}
	}
	return nil
}

// wrap adds context to a database error.
func wrap(err error) error {
	if err != nil {
		return fmt.Errorf("mail index: %w", err)
	}
	return nil
}

// Counts reports how many accepted messages exist and how many are indexed.
func Counts(ctx context.Context, db *sql.DB) (indexed, total int, err error) {
	err = db.QueryRowContext(ctx, `SELECT count(*), COALESCE(sum(EXISTS (SELECT 1 FROM content_items i WHERE i.kind = ? AND i.ref = m.instance_id || '/' || m.id)), 0)
		FROM channel_messages m WHERE `+acceptedSQL, Kind).Scan(&total, &indexed)
	return indexed, total, wrap(err)
}

// BatchSize is how many messages one backfill step indexes.
const BatchSize = 50

// Backfill indexes up to limit accepted, not yet indexed messages with a
// number below before (0 means no bound), newest first. It returns how many
// it indexed, how many failed and the lowest number it looked at (0 when there
// was nothing to look at), which the caller passes as the next bound so a
// message that cannot be indexed does not block the older ones. Running it
// again over indexed mail does nothing, so it is safe at every start.
func Backfill(ctx context.Context, db *sql.DB, before int64, limit int) (done, failed int, lowest int64, err error) {
	if before <= 0 {
		before = 1 << 62
	}
	var ids []int64
	rows, err := db.QueryContext(ctx, `SELECT m.id FROM channel_messages m WHERE m.id < ? AND `+acceptedSQL+`
		AND NOT EXISTS (SELECT 1 FROM content_items i WHERE i.kind = ? AND i.ref = m.instance_id || '/' || m.id)
		ORDER BY m.id DESC LIMIT ?`, before, Kind, limit)
	if err != nil {
		return 0, 0, 0, wrap(err)
	}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, 0, 0, wrap(err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, 0, 0, wrap(err)
	}
	if err := rows.Close(); err != nil {
		return 0, 0, 0, wrap(err)
	}
	for _, id := range ids {
		if ctx.Err() != nil {
			return done, failed, lowest, ctx.Err()
		}
		lowest = id
		if err := syncOne(ctx, db, id); err != nil {
			if _, saveErr := db.ExecContext(ctx, `INSERT INTO mail_index_failures(message_id,reason) VALUES(?,'could not index accepted mail')
 ON CONFLICT(message_id) DO UPDATE SET reason=excluded.reason`, id); saveErr != nil {
				return done, failed, lowest, wrap(saveErr)
			}
			failed++
			continue
		}
		if _, err := db.ExecContext(ctx, `DELETE FROM mail_index_failures WHERE message_id=?`, id); err != nil {
			return done, failed, lowest, wrap(err)
		}
		done++
	}
	return done, failed, lowest, nil
}

// Run indexes all existing accepted mail in the background, in small steps with
// a pause between them so chat and the embedding queue are not starved, then
// returns. The chunks it creates are embedded by the normal queue.
func Run(ctx context.Context, db *sql.DB, pause time.Duration) error {
	var cursor int64
	for {
		_, _, lowest, err := Backfill(ctx, db, cursor, BatchSize)
		if err != nil {
			return err
		}
		if lowest == 0 {
			return nil
		}
		cursor = lowest
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pause):
		}
	}
}

// FailureCount reports unresolved backfill failures for currently eligible mail.
func FailureCount(ctx context.Context, db *sql.DB) (int, error) {
	var n int
	err := db.QueryRowContext(ctx, `SELECT count(*) FROM mail_index_failures f JOIN channel_messages m ON m.id=f.message_id
 WHERE `+acceptedSQL+` AND NOT EXISTS (SELECT 1 FROM content_items i WHERE i.kind=? AND i.ref=m.instance_id || '/' || m.id)`, Kind).Scan(&n)
	return n, wrap(err)
}

// RunRetrying repeats bounded backfill passes so transient failures recover
// without an application restart. Permanent failures remain visible in status.
func RunRetrying(ctx context.Context, db *sql.DB, pause, retry time.Duration, report func(error)) {
	reported := false
	for ctx.Err() == nil {
		err := Run(ctx, db, pause)
		if err != nil && ctx.Err() == nil && !reported {
			if report != nil {
				report(err)
			}
			reported = true
		} else if err == nil {
			reported = false
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(retry):
		}
	}
}

// syncOne runs SyncTx in its own transaction.
func syncOne(ctx context.Context, db *sql.DB, id int64) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return wrap(err)
	}
	defer tx.Rollback()
	if _, err := SyncTx(ctx, tx, id); err != nil {
		return err
	}
	return wrap(tx.Commit())
}
