// This file persists and pages bounded per-worker tool, model and reasoning logs.
package workers

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

// MaxCallLogDetailBytes bounds each stored call-log detail entry in bytes.
const MaxCallLogDetailBytes = 8192

// LogKind classifies one worker call-log entry.
type LogKind string

const (
	LogToolCall   LogKind = "tool_call"
	LogToolResult LogKind = "tool_result"
	LogToolError  LogKind = "tool_error"
	LogModelError LogKind = "model_error"
	LogReasoning  LogKind = "reasoning"
)

// CallLog records one bounded worker execution entry for inspection.
type CallLog struct {
	ID        int64
	CreatedAt time.Time
	Kind      LogKind
	Name      string
	Detail    string
}

// AppendCallLog stores one validated call-log entry for an existing worker.
func (s *Store) AppendCallLog(ctx context.Context, workerID string, kind LogKind, name, detail string) error {
	if !validLogKind(kind) || !validText(name, maxToolBytes, false) ||
		!utf8.ValidString(detail) || len(detail) > MaxCallLogDetailBytes ||
		strings.ContainsRune(name+detail, 0) {
		return errors.New("invalid worker call log")
	}
	if _, err := s.Get(ctx, workerID); err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO worker_call_logs(worker_id, kind, name, detail, created_at)
		VALUES (?, ?, ?, ?, ?)`, workerID, kind, name, detail, nowText()); err != nil {
		return fmt.Errorf("record worker call log: %w", err)
	}
	return nil
}

// CallLogs returns a bounded page of worker call-log entries after afterID.
func (s *Store) CallLogs(ctx context.Context, workerID string, afterID int64, limit int) ([]CallLog, error) {
	if afterID < 0 || limit < 1 || limit > maxPageSize {
		return nil, errors.New("invalid call log page")
	}
	if _, err := s.Get(ctx, workerID); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id, created_at, kind, name, detail
		FROM worker_call_logs WHERE worker_id = ? AND id > ? ORDER BY id LIMIT ?`, workerID, afterID, limit)
	if err != nil {
		return nil, fmt.Errorf("read worker call logs: %w", err)
	}
	defer rows.Close()
	var logs []CallLog
	for rows.Next() {
		var entry CallLog
		var created string
		if err := rows.Scan(&entry.ID, &created, &entry.Kind, &entry.Name, &entry.Detail); err != nil {
			return nil, fmt.Errorf("scan worker call log: %w", err)
		}
		entry.CreatedAt, err = time.Parse(time.RFC3339Nano, created)
		if err != nil {
			return nil, fmt.Errorf("parse call log time: %w", err)
		}
		logs = append(logs, entry)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate worker call logs: %w", err)
	}
	return logs, nil
}

// CallStats counts a worker's tool calls and names the latest one, for a
// quick look at how far a running worker has got.
func (s *Store) CallStats(ctx context.Context, workerID string) (calls int, last string, err error) {
	if err = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM worker_call_logs WHERE worker_id = ? AND kind = ?`,
		workerID, LogToolCall).Scan(&calls); err != nil {
		return 0, "", fmt.Errorf("count worker tool calls: %w", err)
	}
	err = s.db.QueryRowContext(ctx, `SELECT name FROM worker_call_logs WHERE worker_id = ? AND kind = ? ORDER BY id DESC LIMIT 1`,
		workerID, LogToolCall).Scan(&last)
	if errors.Is(err, sql.ErrNoRows) {
		return calls, "", nil
	}
	if err != nil {
		return 0, "", fmt.Errorf("read last worker tool call: %w", err)
	}
	return calls, last, nil
}

// validLogKind checks whether kind is a recognized worker call-log classification.
func validLogKind(kind LogKind) bool {
	switch kind {
	case LogToolCall, LogToolResult, LogToolError, LogModelError, LogReasoning:
		return true
	default:
		return false
	}
}
