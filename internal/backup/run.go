// This file runs the backup housekeeping loop: due scheduled backups with
// verify-before-purge retention, and the expiry sweep for one-time archives.
package backup

import (
	"context"
	"log"
	"time"
)

// runInterval is how often the loop checks whether a scheduled backup is due
// and whether one-time archives have expired.
const runInterval = time.Minute

// Run runs the housekeeping loop until ctx ends. A failed tick is logged and
// retried on the next one; a bad archive never stops the loop, because the
// verify-before-purge order means the previous archives are still intact.
func (s *Service) Run(ctx context.Context) {
	if err := s.runOnce(ctx, time.Now()); err != nil && ctx.Err() == nil {
		log.Printf("backup: %v", err)
	}
	ticker := time.NewTicker(runInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := s.runOnce(ctx, time.Now()); err != nil && ctx.Err() == nil {
				log.Printf("backup: %v", err)
			}
		}
	}
}

// runOnce does one housekeeping pass at the given time: sweep expired one-time
// archives, then create a scheduled backup when one is due, verify it, purge
// older scheduled archives beyond the retention count and record the run. The
// verify happens before the purge, so a bad new backup never costs an older
// good one, and the run is only marked after the purge, so a failed pass is
// retried in full on the next tick.
func (s *Service) runOnce(ctx context.Context, now time.Time) error {
	if _, err := SweepOneTime(s.dir, now, OneTimeMaxAge); err != nil {
		return err
	}
	sch, err := s.Schedule(ctx)
	if err != nil {
		return err
	}
	if !sch.Enabled {
		return nil
	}
	if !sch.LastRun.IsZero() && now.Sub(sch.LastRun) < intervalDuration(sch.Interval) {
		return nil
	}
	passphrase, err := readPassphraseFile(s.passphrasePath())
	if err != nil {
		return err
	}
	info, err := s.Create(ctx, false, passphrase)
	if err != nil {
		return err
	}
	if err := s.Verify(info.Name, passphrase); err != nil {
		return err
	}
	if _, err := Purge(s.dir, sch.Retention); err != nil {
		return err
	}
	return s.MarkRun(ctx, now)
}
