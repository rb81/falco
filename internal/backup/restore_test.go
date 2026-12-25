package backup

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// stageArchive creates a one-time archive and stages it, returning the
// archive name and the staging directory.
func stageArchive(t *testing.T, svc *Service, pass string, now time.Time) (string, string) {
	t.Helper()
	info, err := svc.Create(context.Background(), true, pass)
	if err != nil {
		t.Fatal(err)
	}
	staged, err := svc.Stage(filepath.Join(svc.Dir(), info.Name), pass, now)
	if err != nil {
		t.Fatal(err)
	}
	return info.Name, staged
}

func TestStageAndApply(t *testing.T) {
	svc := testService(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	const pass = "correct horse battery staple"

	// The live database gains a row after the archive is taken, so the
	// restored copy is distinguishable from the current one.
	name, _ := stageArchive(t, svc, pass, now)
	if _, err := svc.db.ExecContext(ctx, `CREATE TABLE marker(y TEXT)`); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.db.ExecContext(ctx, `INSERT INTO marker VALUES ('live')`); err != nil {
		t.Fatal(err)
	}

	if got, ok := svc.StagedRestore(); !ok || got == "" {
		t.Fatalf("StagedRestore = %q, %v", got, ok)
	}
	dataDir := filepath.Dir(svc.Dir())
	applied, err := ApplyStaged(dataDir, now)
	if err != nil {
		t.Fatal(err)
	}
	if !applied {
		t.Fatal("ApplyStaged did not apply a waiting restore")
	}

	// The restored database is the archived snapshot: it has no marker table.
	dbPath := filepath.Join(dataDir, "falco.db")
	if _, err := os.Stat(dbPath); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "keys", "master.key")); err != nil {
		t.Errorf("restored master key missing: %v", err)
	}
	restored, err := os.ReadFile(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(restored), "marker") {
		t.Error("restored database contains the post-archive marker table")
	}

	// The previous data directory survives as a rollback copy with the marker.
	parent := filepath.Dir(dataDir)
	entries, err := os.ReadDir(parent)
	if err != nil {
		t.Fatal(err)
	}
	var rollback string
	for _, e := range entries {
		if e.IsDir() && strings.HasPrefix(e.Name(), filepath.Base(dataDir)+".pre-restore-") {
			rollback = filepath.Join(parent, e.Name())
		}
	}
	if rollback == "" {
		t.Fatal("no rollback copy left behind")
	}
	old, err := os.ReadFile(filepath.Join(rollback, "falco.db"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(old), "marker") {
		t.Error("rollback copy lost the live marker table")
	}
	// The staging area is gone from the restored directory.
	if _, err := os.Stat(filepath.Join(dataDir, stagingDirName)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("staging area still present in the restored data directory: %v", err)
	}
	_ = name
}

func TestStageWrongPassphrase(t *testing.T) {
	svc := testService(t)
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	info, err := svc.Create(context.Background(), true, "correct horse battery staple")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Stage(filepath.Join(svc.Dir(), info.Name), "wrong passphrase entirely", now); !errors.Is(err, ErrWrongPassphrase) {
		t.Fatalf("Stage with wrong passphrase = %v, want ErrWrongPassphrase", err)
	}
	if _, ok := svc.StagedRestore(); ok {
		t.Error("a failed stage left a staged restore behind")
	}
}

func TestStageReplacesPrevious(t *testing.T) {
	svc := testService(t)
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	const pass = "correct horse battery staple"
	_, first := stageArchive(t, svc, pass, now)
	_, second := stageArchive(t, svc, pass, now.Add(time.Minute))
	if first == second {
		t.Fatal("two stages produced the same directory")
	}
	if _, err := os.Stat(first); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the previous staged restore was not replaced: %v", err)
	}
	if _, err := os.Stat(second); err != nil {
		t.Errorf("the new staged restore is missing: %v", err)
	}
}

func TestStageBadArchiveKeepsPrevious(t *testing.T) {
	svc := testService(t)
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	const pass = "correct horse battery staple"
	_, first := stageArchive(t, svc, pass, now)

	// A corrupt archive must not destroy the good staged restore.
	bad := filepath.Join(t.TempDir(), "bad"+Extension)
	if err := os.WriteFile(bad, []byte("not an archive"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Stage(bad, pass, now.Add(time.Minute)); err == nil {
		t.Fatal("staging a corrupt archive succeeded")
	}
	if _, err := os.Stat(first); err != nil {
		t.Errorf("the good staged restore was destroyed by a bad one: %v", err)
	}
}

func TestApplyStagedNone(t *testing.T) {
	svc := testService(t)
	dataDir := filepath.Dir(svc.Dir())
	applied, err := ApplyStaged(dataDir, time.Now())
	if err != nil || applied {
		t.Errorf("ApplyStaged with nothing staged = %v, %v", applied, err)
	}
}

func TestApplyStagedRefusesInvalid(t *testing.T) {
	svc := testService(t)
	dataDir := filepath.Dir(svc.Dir())
	// A staging directory whose contents fail the integrity check.
	bogus := filepath.Join(dataDir, stagingDirName, "20261225-120000")
	if err := os.MkdirAll(filepath.Join(bogus, "keys"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bogus, "falco.db"), []byte("garbage"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bogus, "keys", "master.key"), make([]byte, masterKeyLen), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ApplyStaged(dataDir, time.Now()); err == nil {
		t.Fatal("ApplyStaged accepted an invalid staged restore")
	}
	// The live data directory is untouched.
	if _, err := os.Stat(filepath.Join(dataDir, "falco.db")); err != nil {
		t.Errorf("live database touched by a refused restore: %v", err)
	}
}

func TestApplyStagedRefusesMultiple(t *testing.T) {
	svc := testService(t)
	dataDir := filepath.Dir(svc.Dir())
	root := filepath.Join(dataDir, stagingDirName)
	for _, name := range []string{"20261225-120000", "20261225-120100"} {
		if err := os.MkdirAll(filepath.Join(root, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := ApplyStaged(dataDir, time.Now()); err == nil {
		t.Fatal("ApplyStaged accepted two staged restores")
	}
}

func TestApplyStagedRecoversRollback(t *testing.T) {
	// An interrupted swap: the data directory is missing and exactly one
	// rollback copy sits next to it.
	parent := t.TempDir()
	dataDir := filepath.Join(parent, "falco")
	rollback := filepath.Join(parent, "falco.pre-restore-20261225-120000")
	if err := os.MkdirAll(rollback, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rollback, "falco.db"), []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	applied, err := ApplyStaged(dataDir, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if applied {
		t.Error("recovery reported a restore as applied")
	}
	if _, err := os.Stat(filepath.Join(dataDir, "falco.db")); err != nil {
		t.Errorf("rollback copy was not moved back: %v", err)
	}
	if _, err := os.Stat(rollback); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("rollback copy still present after recovery: %v", err)
	}
}
