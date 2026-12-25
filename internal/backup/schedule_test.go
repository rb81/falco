package backup

import (
	"context"
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"falco/internal/storage"
)

// testService builds a Service over a real migrated database and a strict-mode
// master key, with cheap key-derivation parameters.
func testService(t *testing.T) *Service {
	t.Helper()
	dataDir := t.TempDir()
	keys := filepath.Join(dataDir, "keys")
	if err := os.MkdirAll(keys, 0o700); err != nil {
		t.Fatal(err)
	}
	key := make([]byte, masterKeyLen)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(keys, "master.key"), key, 0o600); err != nil {
		t.Fatal(err)
	}
	db, err := storage.Open(context.Background(), filepath.Join(dataDir, "falco.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	svc := New(db, dataDir)
	svc.Options = fastOptions
	return svc
}

func TestScheduleDefaults(t *testing.T) {
	svc := testService(t)
	sch, err := svc.Schedule(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if sch.Enabled || sch.Interval != "daily" || sch.Retention != 7 || !sch.LastRun.IsZero() {
		t.Errorf("default schedule = %+v", sch)
	}
}

func TestSaveScheduleValidation(t *testing.T) {
	svc := testService(t)
	ctx := context.Background()
	cases := []struct {
		name string
		sch  Schedule
		pass string
		want error
	}{
		{"bad interval", Schedule{Enabled: false, Interval: "hourly", Retention: 7}, "", ErrInvalid},
		{"retention zero", Schedule{Enabled: false, Interval: "daily", Retention: 0}, "", ErrInvalid},
		{"retention too high", Schedule{Enabled: false, Interval: "daily", Retention: 101}, "", ErrInvalid},
		{"enable without passphrase", Schedule{Enabled: true, Interval: "daily", Retention: 7}, "", ErrInvalid},
		{"short passphrase", Schedule{Enabled: true, Interval: "daily", Retention: 7}, "short", ErrShortPassphrase},
	}
	for _, c := range cases {
		if err := svc.SaveSchedule(ctx, c.sch, c.pass); !errors.Is(err, c.want) {
			t.Errorf("%s: SaveSchedule = %v, want %v", c.name, err, c.want)
		}
	}
}

func TestSaveScheduleRoundTrip(t *testing.T) {
	svc := testService(t)
	ctx := context.Background()
	const pass = "correct horse battery staple"

	if err := svc.SaveSchedule(ctx, Schedule{Enabled: true, Interval: "weekly", Retention: 5}, pass); err != nil {
		t.Fatal(err)
	}
	sch, err := svc.Schedule(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !sch.Enabled || sch.Interval != "weekly" || sch.Retention != 5 || !sch.LastRun.IsZero() {
		t.Errorf("saved schedule = %+v", sch)
	}
	if !svc.PassphraseSet() {
		t.Fatal("passphrase file missing after enable")
	}
	got, err := readPassphraseFile(svc.passphrasePath())
	if err != nil || got != pass {
		t.Errorf("readPassphraseFile = %q, %v", got, err)
	}

	// Saving without a passphrase keeps the file.
	if err := svc.SaveSchedule(ctx, Schedule{Enabled: true, Interval: "daily", Retention: 7}, ""); err != nil {
		t.Fatal(err)
	}
	got, err = readPassphraseFile(svc.passphrasePath())
	if err != nil || got != pass {
		t.Errorf("passphrase changed on a save without one: %q, %v", got, err)
	}

	// A run time survives a save that keeps the schedule enabled...
	at := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	if err := svc.MarkRun(ctx, at); err != nil {
		t.Fatal(err)
	}
	if err := svc.SaveSchedule(ctx, Schedule{Enabled: true, Interval: "daily", Retention: 7}, ""); err != nil {
		t.Fatal(err)
	}
	sch, _ = svc.Schedule(ctx)
	if !sch.LastRun.Equal(at) {
		t.Errorf("last run lost on an enabled save: %v", sch.LastRun)
	}

	// ...but disabling removes the passphrase file and forgets the run, and
	// re-enabling makes the first backup due at once.
	if err := svc.SaveSchedule(ctx, Schedule{Enabled: false, Interval: "daily", Retention: 7}, ""); err != nil {
		t.Fatal(err)
	}
	if svc.PassphraseSet() {
		t.Error("passphrase file still present after disable")
	}
	if err := svc.SaveSchedule(ctx, Schedule{Enabled: true, Interval: "daily", Retention: 7}, pass); err != nil {
		t.Fatal(err)
	}
	sch, _ = svc.Schedule(ctx)
	if !sch.LastRun.IsZero() {
		t.Errorf("re-enable kept the old last run: %v", sch.LastRun)
	}
}

func TestPassphraseFileStrictness(t *testing.T) {
	svc := testService(t)
	path := svc.passphrasePath()
	const pass = "correct horse battery staple"

	if err := writePassphraseFile(path, pass); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Errorf("passphrase file mode = %o, want 600", st.Mode().Perm())
	}

	// A world-readable file is refused.
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := readPassphraseFile(path); err == nil {
		t.Error("readPassphraseFile accepted a 0644 file")
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}

	// A hard link is refused.
	link := filepath.Join(filepath.Dir(path), "linked")
	if err := os.Link(path, link); err != nil {
		t.Fatal(err)
	}
	if _, err := readPassphraseFile(path); err == nil {
		t.Error("readPassphraseFile accepted a file with two links")
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}

	// A symlink at the final component is refused for write and read.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "target")
	if err := os.WriteFile(target, []byte(pass), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	if err := writePassphraseFile(path, pass); err == nil {
		t.Error("writePassphraseFile followed a symlink")
	}
	if _, err := readPassphraseFile(path); err == nil {
		t.Error("readPassphraseFile followed a symlink")
	}
}

func TestRunOnceSchedule(t *testing.T) {
	svc := testService(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	const pass = "correct horse battery staple"

	// Disabled: a pass creates and sweeps nothing.
	if err := svc.runOnce(ctx, now); err != nil {
		t.Fatal(err)
	}
	assertScheduledCount(t, svc, 0)

	// Enabled: the first pass runs at once and marks the run.
	if err := svc.SaveSchedule(ctx, Schedule{Enabled: true, Interval: "daily", Retention: 2}, pass); err != nil {
		t.Fatal(err)
	}
	if err := svc.runOnce(ctx, now); err != nil {
		t.Fatal(err)
	}
	assertScheduledCount(t, svc, 1)
	sch, _ := svc.Schedule(ctx)
	if !sch.LastRun.Equal(now) {
		t.Errorf("last run = %v, want %v", sch.LastRun, now)
	}

	// An hour later the daily backup is not due.
	if err := svc.runOnce(ctx, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	assertScheduledCount(t, svc, 1)

	// A day later it is due; a second day later the retention count purges the
	// oldest, and every archive that remains verifies.
	if err := svc.runOnce(ctx, now.Add(25*time.Hour)); err != nil {
		t.Fatal(err)
	}
	assertScheduledCount(t, svc, 2)
	if err := svc.runOnce(ctx, now.Add(49*time.Hour)); err != nil {
		t.Fatal(err)
	}
	assertScheduledCount(t, svc, 2)
	infos, err := svc.List()
	if err != nil {
		t.Fatal(err)
	}
	for _, in := range infos {
		if in.OneTime {
			continue
		}
		if err := svc.Verify(in.Name, pass); err != nil {
			t.Errorf("scheduled archive %s does not verify: %v", in.Name, err)
		}
	}
}

// assertScheduledCount checks how many scheduled archives the service lists.
func assertScheduledCount(t *testing.T, svc *Service, want int) {
	t.Helper()
	infos, err := svc.List()
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, in := range infos {
		if !in.OneTime {
			n++
		}
	}
	if n != want {
		t.Errorf("scheduled archives = %d, want %d", n, want)
	}
}

func TestRunOnceSweepsOneTime(t *testing.T) {
	svc := testService(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)

	// A one-time archive older than the expiry is removed even with the
	// schedule disabled; a recent one and a scheduled one stay.
	old := Name(now.Add(-8*24*time.Hour), true)
	recent := Name(now.Add(-time.Hour), true)
	scheduled := Name(now.Add(-30*24*time.Hour), false)
	if err := os.MkdirAll(svc.Dir(), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{old, recent, scheduled} {
		if err := os.WriteFile(filepath.Join(svc.Dir(), name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := svc.runOnce(ctx, now); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(svc.Dir(), old)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("expired one-time archive was not swept: %v", err)
	}
	for _, name := range []string{recent, scheduled} {
		if _, err := os.Stat(filepath.Join(svc.Dir(), name)); err != nil {
			t.Errorf("%s was swept: %v", name, err)
		}
	}
}

func TestRunOnceFailsClosedWithoutPassphrase(t *testing.T) {
	svc := testService(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	const pass = "correct horse battery staple"

	// Enable, then remove the passphrase file behind the schedule's back: the
	// pass must fail before creating anything, so no archive appears and no
	// purge runs.
	if err := svc.SaveSchedule(ctx, Schedule{Enabled: true, Interval: "daily", Retention: 1}, pass); err != nil {
		t.Fatal(err)
	}
	if err := removePassphraseFile(svc.passphrasePath()); err != nil {
		t.Fatal(err)
	}
	if err := svc.runOnce(ctx, now); err == nil {
		t.Fatal("runOnce without a passphrase file succeeded")
	}
	assertScheduledCount(t, svc, 0)
}
