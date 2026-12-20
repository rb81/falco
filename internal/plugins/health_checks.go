// This file binds health writes to the latest started check so stale checks cannot replace newer results.
package plugins

import (
	"context"
	"crypto/rand"
	"fmt"
	"time"
)

// BeginHealthCheck replaces the account's check token and clears prior health before bounded work starts.
func (s *Store) BeginHealthCheck(ctx context.Context, instanceID, adapter string) ([]byte, error) {
	token := make([]byte, 16)
	if _, err := rand.Read(token); err != nil {
		return nil, fmt.Errorf("create health check token: %w", err)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, `INSERT INTO instance_health_checks(instance_id, token)
		SELECT i.id, ? FROM plugin_instances i JOIN plugins p
		 ON p.id = i.plugin_id AND p.version = i.plugin_version
		WHERE i.id = ? AND p.adapter = ?
		ON CONFLICT(instance_id) DO UPDATE SET token = excluded.token`, token, instanceID, adapter)
	if err != nil {
		return nil, err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return nil, err
	}
	if count != 1 {
		return nil, ErrNotFound
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM instance_health WHERE instance_id = ?`, instanceID); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return token, nil
}

// FinishHealthCheck writes only if this check is still current, then retires its token atomically.
func (s *Store) FinishHealthCheck(ctx context.Context, instanceID string, token []byte, state, detail string) (bool, error) {
	if len(token) != 16 || (state != "ok" && state != "error") {
		return false, ErrInvalid
	}
	if len(detail) > 500 {
		detail = detail[:500]
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, `INSERT INTO instance_health(instance_id, state, detail, checked_at)
		SELECT ?, ?, ?, ? WHERE EXISTS
		 (SELECT 1 FROM instance_health_checks WHERE instance_id = ? AND token = ?)
		ON CONFLICT(instance_id) DO UPDATE SET state = excluded.state, detail = excluded.detail,
		 checked_at = excluded.checked_at`,
		instanceID, state, detail, time.Now().UTC().Format(time.RFC3339), instanceID, token)
	if err != nil {
		return false, err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM instance_health_checks WHERE instance_id = ? AND token = ?`, instanceID, token); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return count == 1, nil
}

// AbandonHealthCheck retires only the caller's token, without disturbing a newer check or its health.
func (s *Store) AbandonHealthCheck(ctx context.Context, instanceID string, token []byte) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM instance_health_checks WHERE instance_id = ? AND token = ?`, instanceID, token)
	return err
}
