// This file stores the backup schedule and guards the passphrase scheduled
// backups run with. The passphrase lives in a separate owner-only file in the
// keys directory, never in the database: an archive contains the database and
// the master key, so a passphrase stored in the database could be recovered
// from the archive itself and would protect nothing.
package backup

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// Schedule is the saved backup schedule. Interval is "daily" or "weekly";
// Retention is how many scheduled archives are kept; LastRun is zero when no
// scheduled backup has run yet.
type Schedule struct {
	Enabled   bool
	Interval  string
	Retention int
	LastRun   time.Time
}

// DefaultSchedule is what a fresh installation uses before anything is saved.
var DefaultSchedule = Schedule{Enabled: false, Interval: "daily", Retention: 7}

// intervalDuration maps a schedule interval to its length.
func intervalDuration(interval string) time.Duration {
	if interval == "weekly" {
		return 7 * 24 * time.Hour
	}
	return 24 * time.Hour
}

// passphrasePath is the owner-only file holding the scheduled-backup
// passphrase, beside the master key but excluded from archives.
func (s *Service) passphrasePath() string {
	return filepath.Join(s.dataDir, "keys", "backup.passphrase")
}

// Schedule reads the saved schedule; a database with no row yet answers the
// defaults.
func (s *Service) Schedule(ctx context.Context) (Schedule, error) {
	var enabled int
	var interval, lastRun string
	var retention int
	err := s.db.QueryRowContext(ctx, `SELECT enabled, interval, retention, last_run FROM backup_schedule WHERE id = 1`).
		Scan(&enabled, &interval, &retention, &lastRun)
	if errors.Is(err, sql.ErrNoRows) {
		return DefaultSchedule, nil
	}
	if err != nil {
		return Schedule{}, fmt.Errorf("backup: read schedule: %w", err)
	}
	sch := Schedule{Enabled: enabled == 1, Interval: interval, Retention: retention}
	if lastRun != "" {
		at, err := time.Parse(time.RFC3339Nano, lastRun)
		if err != nil {
			return Schedule{}, fmt.Errorf("backup: parse last run: %w", err)
		}
		sch.LastRun = at
	}
	return sch, nil
}

// SaveSchedule validates and stores a schedule. When enabling, a passphrase is
// required: a new one is written to the owner-only file, or the existing file
// is kept when the field is left empty. Disabling removes the file. Enabling
// resets the last-run time, so the first scheduled backup is due at once;
// changing the passphrase leaves older archives on the old one (the UI warns).
func (s *Service) SaveSchedule(ctx context.Context, sch Schedule, passphrase string) error {
	if sch.Interval != "daily" && sch.Interval != "weekly" {
		return fmt.Errorf("%w: interval must be daily or weekly", ErrInvalid)
	}
	if sch.Retention < 1 || sch.Retention > 100 {
		return fmt.Errorf("%w: retention must be between 1 and 100", ErrInvalid)
	}
	current, err := s.Schedule(ctx)
	if err != nil {
		return err
	}
	if sch.Enabled {
		if passphrase != "" {
			if err := checkPassphrase(passphrase); err != nil {
				return err
			}
			if err := writePassphraseFile(s.passphrasePath(), passphrase); err != nil {
				return fmt.Errorf("backup: store passphrase: %w", err)
			}
		} else if !s.PassphraseSet() {
			return fmt.Errorf("%w: a passphrase is required to switch on scheduled backups", ErrInvalid)
		}
	} else if err := removePassphraseFile(s.passphrasePath()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("backup: remove passphrase: %w", err)
	}
	lastRun := current.LastRun
	if sch.Enabled != current.Enabled {
		// A fresh enable runs the first backup at once; a disable forgets when
		// the last one ran.
		lastRun = time.Time{}
	}
	lastRunText := ""
	if !lastRun.IsZero() {
		lastRunText = lastRun.UTC().Format(time.RFC3339Nano)
	}
	enabled := 0
	if sch.Enabled {
		enabled = 1
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO backup_schedule(id, enabled, interval, retention, last_run)
		VALUES (1, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET enabled = excluded.enabled, interval = excluded.interval,
		retention = excluded.retention, last_run = excluded.last_run`,
		enabled, sch.Interval, sch.Retention, lastRunText)
	if err != nil {
		return fmt.Errorf("backup: save schedule: %w", err)
	}
	return nil
}

// MarkRun records that a scheduled backup ran at the given time.
func (s *Service) MarkRun(ctx context.Context, at time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE backup_schedule SET last_run = ? WHERE id = 1`, at.UTC().Format(time.RFC3339Nano))
	if err != nil {
		return fmt.Errorf("backup: mark run: %w", err)
	}
	return nil
}

// PassphraseSet reports whether the owner-only passphrase file exists.
func (s *Service) PassphraseSet() bool {
	_, err := os.Stat(s.passphrasePath())
	return err == nil
}
