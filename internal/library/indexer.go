// This file is the Library's background indexer. It takes queued files one at
// a time, converts the original to text with internal/docconv and saves the
// text as a content item, which puts its chunks on the existing embedding
// queue. A failure is recorded on the file with a reason that is safe to show.
// One file at a time keeps memory use low: a file may expand to hundreds of
// megabytes of XML while it is read.
package library

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"falco/internal/content"
	"falco/internal/docconv"
)

// pollDelay is how long the indexer sleeps when no one woke it.
const pollDelay = 5 * time.Second

// Run converts queued files until ctx ends. A file left "converting" by an
// earlier run (a crash or restart) is queued again first.
func (s *Store) Run(ctx context.Context) {
	if _, err := s.db.ExecContext(ctx, `UPDATE library_files SET status = 'queued' WHERE status = 'converting'`); err != nil {
		return
	}
	for ctx.Err() == nil {
		busy, err := s.Step(ctx)
		if err == nil && busy {
			continue
		}
		select {
		case <-ctx.Done():
		case <-s.wake:
		case <-time.After(pollDelay):
		}
	}
}

// Step converts the oldest queued file. It reports whether it found one.
func (s *Store) Step(ctx context.Context) (bool, error) {
	var id string
	var data []byte
	var size int64
	var hash string
	err := s.db.QueryRowContext(ctx, `UPDATE library_files SET status = 'converting', updated_at = ?
		WHERE id = (SELECT id FROM library_files WHERE status = 'queued' ORDER BY created_at, id LIMIT 1)
		RETURNING id, data, size, hash`, time.Now().UTC().Format(time.RFC3339Nano)).Scan(&id, &data, &size, &hash)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("claim library file: %w", err)
	}
	if err := verifyOriginal(data, size, hash); err != nil {
		return true, s.fail(ctx, id, "stored original failed integrity verification")
	}
	res, convErr := docconv.Convert(ctx, data)
	if ctx.Err() != nil {
		// Shutting down: put the file back instead of failing it.
		_, _ = s.db.ExecContext(context.WithoutCancel(ctx), `UPDATE library_files SET status = 'queued' WHERE id = ? AND status = 'converting'`, id)
		return true, ctx.Err()
	}
	if convErr != nil {
		return true, s.fail(ctx, id, convErr.Error())
	}
	if err := s.finish(ctx, id, res); err != nil {
		return true, s.fail(ctx, id, "could not index this file")
	}
	return true, nil
}

// fail records a failure on a file that is still being converted.
func (s *Store) fail(ctx context.Context, id, reason string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE library_files SET status = 'failed', reason = ?, updated_at = ?
		WHERE id = ? AND status = 'converting'`, reason, time.Now().UTC().Format(time.RFC3339Nano), id)
	return err
}

// finish saves the text and marks the file ready in one transaction. It does
// nothing if the file was deleted or queued again meanwhile, so a late result
// never resurrects a deleted file or overwrites a newer request.
func (s *Store) finish(ctx context.Context, id string, res docconv.Result) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var name string
	err = tx.QueryRowContext(ctx, `SELECT name FROM library_files WHERE id = ? AND status = 'converting'`, id).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	// The text is saved untagged: scope comes from the file's tag rows.
	info, err := content.SaveTx(ctx, tx, content.Item{Kind: Kind, Ref: id, Title: name}, res.Text, content.Options{})
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE library_files SET status = 'ready', reason = '', format = ?, units = ?, text_bytes = ?, truncated = ?, updated_at = ?
		WHERE id = ?`, string(res.Format), res.Units, info.Bytes, res.Truncated || info.Truncated, time.Now().UTC().Format(time.RFC3339Nano), id); err != nil {
		return err
	}
	return tx.Commit()
}
