package backup

import (
	"context"
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"falco/internal/storage"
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
	applied, rollback, err := ApplyStaged(dataDir, now)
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

	// The previous data survives as a rollback copy inside the data directory,
	// at the path ApplyStaged returned.
	if filepath.Dir(rollback) != filepath.Join(dataDir, rollbackDirName) {
		t.Errorf("rollback copy at %s, want inside %s", rollback, filepath.Join(dataDir, rollbackDirName))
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
	applied, _, err := ApplyStaged(dataDir, time.Now())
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
	if _, _, err := ApplyStaged(dataDir, time.Now()); err == nil {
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
	if _, _, err := ApplyStaged(dataDir, time.Now()); err == nil {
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
	applied, _, err := ApplyStaged(dataDir, time.Now())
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

// writeApplyMarker writes the marker file an interrupted swap leaves behind.
func writeApplyMarker(t *testing.T, dataDir, rollbackRel, phase, stagedName string) {
	t.Helper()
	root := filepath.Join(dataDir, stagingDirName)
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, applyingMarker), []byte(rollbackRel+" "+phase+" "+stagedName), 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestApplyStagedRecoversSettingAside covers an interruption while the old
// data was moving out to the rollback copy: one child already moved, one copy
// interrupted (partial in the rollback, original still in place), the rest
// untouched. Recovery must restore the originals and drop the partial.
func TestApplyStagedRecoversSettingAside(t *testing.T) {
	dataDir := t.TempDir()
	stagedName := "20261226-090557"
	tsName := "20261226-090600"
	rollback := filepath.Join(dataDir, rollbackDirName, tsName)
	stagedPath := filepath.Join(dataDir, stagingDirName, stagedName)
	for _, dir := range []string{rollback, filepath.Join(rollback, "keys"), filepath.Join(stagedPath, "keys")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// The original still in place; its interrupted partial copy in rollback.
	// Note dataDir/keys does not exist: it already moved out cleanly.
	if err := os.WriteFile(filepath.Join(dataDir, "falco.db"), []byte("old-full"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rollback, "falco.db"), []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}
	// A child that already moved out cleanly, and one not yet touched.
	if err := os.WriteFile(filepath.Join(rollback, "keys", "master.key"), make([]byte, masterKeyLen), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "extra.txt"), []byte("extra"), 0o600); err != nil {
		t.Fatal(err)
	}
	// The staged restore, untouched by phase 1.
	if err := os.WriteFile(filepath.Join(stagedPath, "falco.db"), []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stagedPath, "keys", "master.key"), make([]byte, masterKeyLen), 0o600); err != nil {
		t.Fatal(err)
	}
	writeApplyMarker(t, dataDir, filepath.Join(rollbackDirName, tsName), phaseSettingAside, stagedName)

	applied, _, err := ApplyStaged(dataDir, time.Now())
	if err != nil || applied {
		t.Fatalf("ApplyStaged after interruption = %v, %v; want nil, false", applied, err)
	}
	// The full original won over the partial copy.
	if data, err := os.ReadFile(filepath.Join(dataDir, "falco.db")); err != nil || string(data) != "old-full" {
		t.Errorf("falco.db = %q, %v; want the full original", data, err)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "keys", "master.key")); err != nil {
		t.Errorf("moved child not restored: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "extra.txt")); err != nil {
		t.Errorf("untouched child lost: %v", err)
	}
	if _, err := os.Stat(rollback); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("rollback copy still present: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dataDir, stagingDirName, applyingMarker)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("marker still present: %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(stagedPath, "falco.db")); err != nil || string(data) != "new" {
		t.Errorf("staged restore damaged: %q, %v", data, err)
	}
}

// TestApplyStagedRecoversApplying covers an interruption while the staged
// content was moving in: the old data fully set aside, one new child already
// moved into the data directory, the rest still staged. Recovery must put the
// new child back into the staged directory and the old data back in place,
// without disturbing the rollback area itself.
func TestApplyStagedRecoversApplying(t *testing.T) {
	dataDir := t.TempDir()
	stagedName := "20261226-090557"
	tsName := "20261226-090600"
	rollback := filepath.Join(dataDir, rollbackDirName, tsName)
	stagedPath := filepath.Join(dataDir, stagingDirName, stagedName)
	for _, dir := range []string{rollback, filepath.Join(rollback, "keys"), filepath.Join(stagedPath, "keys")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// Old data fully set aside in the rollback copy.
	if err := os.WriteFile(filepath.Join(rollback, "falco.db"), []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rollback, "keys", "master.key"), make([]byte, masterKeyLen), 0o600); err != nil {
		t.Fatal(err)
	}
	// One new child already moved in; the rest still staged.
	if err := os.WriteFile(filepath.Join(dataDir, "falco.db"), []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stagedPath, "keys", "master.key"), make([]byte, masterKeyLen), 0o600); err != nil {
		t.Fatal(err)
	}
	writeApplyMarker(t, dataDir, filepath.Join(rollbackDirName, tsName), phaseApplying, stagedName)

	applied, _, err := ApplyStaged(dataDir, time.Now())
	if err != nil || applied {
		t.Fatalf("ApplyStaged after interruption = %v, %v; want nil, false", applied, err)
	}
	// Old data back in place.
	if data, err := os.ReadFile(filepath.Join(dataDir, "falco.db")); err != nil || string(data) != "old" {
		t.Errorf("falco.db = %q, %v; want the old data back", data, err)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "keys", "master.key")); err != nil {
		t.Errorf("old keys not restored: %v", err)
	}
	// The staged restore is whole again: the moved-in child went back.
	if data, err := os.ReadFile(filepath.Join(stagedPath, "falco.db")); err != nil || string(data) != "new" {
		t.Errorf("staged falco.db = %q, %v; want it back in the staging area", data, err)
	}
	if _, err := os.Stat(filepath.Join(stagedPath, "keys", "master.key")); err != nil {
		t.Errorf("staged keys damaged: %v", err)
	}
	if _, err := os.Stat(rollback); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("rollback copy still present: %v", err)
	}
}

// TestApplyStagedFailureUndoesSwap: a swap that fails right after it began is
// undone and reported as ErrRestoreRecovered, with the data and the staged
// restore whole, so startup can continue.
func TestApplyStagedFailureUndoesSwap(t *testing.T) {
	svc := testService(t)
	now := time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC)
	const pass = "correct horse battery staple"
	stageArchive(t, svc, pass, now)
	dataDir := filepath.Dir(svc.Dir())

	real := osRename
	osRename = func(src, dst string) error { return errors.New("simulated disk failure") }
	t.Cleanup(func() { osRename = real })

	applied, _, err := ApplyStaged(dataDir, now)
	if !errors.Is(err, ErrRestoreRecovered) {
		t.Fatalf("ApplyStaged error = %v, want ErrRestoreRecovered", err)
	}
	if applied {
		t.Error("a failed swap reported applied")
	}
	if _, err := os.Stat(filepath.Join(dataDir, "falco.db")); err != nil {
		t.Errorf("live database touched: %v", err)
	}
	if _, ok := svc.StagedRestore(); !ok {
		t.Error("staged restore lost after the failed swap")
	}
	assertNoRollbackLeftovers(t, dataDir)
	if _, err := os.Stat(filepath.Join(dataDir, stagingDirName, applyingMarker)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("marker left behind: %v", err)
	}
}

// TestApplyStagedFailureMidApply: the swap fails in phase 2, after the old
// data was set aside; recovery must put the old data back and leave the
// staged restore whole.
func TestApplyStagedFailureMidApply(t *testing.T) {
	svc := testService(t)
	now := time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC)
	const pass = "correct horse battery staple"
	stageArchive(t, svc, pass, now)
	dataDir := filepath.Dir(svc.Dir())
	// A real swap runs before the database is opened.
	if err := svc.db.Close(); err != nil {
		t.Fatal(err)
	}

	real := osRename
	osRename = func(src, dst string) error {
		if strings.Contains(src, stagingDirName) {
			return errors.New("simulated failure moving staged content")
		}
		return real(src, dst)
	}
	t.Cleanup(func() { osRename = real })

	applied, _, err := ApplyStaged(dataDir, now)
	if !errors.Is(err, ErrRestoreRecovered) {
		t.Fatalf("ApplyStaged error = %v, want ErrRestoreRecovered", err)
	}
	if applied {
		t.Error("a failed swap reported applied")
	}
	if _, err := os.Stat(filepath.Join(dataDir, "falco.db")); err != nil {
		t.Errorf("old data not put back: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "keys", "master.key")); err != nil {
		t.Errorf("old keys not put back: %v", err)
	}
	if _, ok := svc.StagedRestore(); !ok {
		t.Error("staged restore lost after the failed swap")
	}
	assertNoRollbackLeftovers(t, dataDir)
}

// assertNoRollbackLeftovers checks no rollback copy or marker survived.
func assertNoRollbackLeftovers(t *testing.T, dataDir string) {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(dataDir, rollbackDirName))
	if err == nil {
		for _, e := range entries {
			t.Errorf("rollback copy left behind: %s", e.Name())
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		t.Errorf("read rollback area: %v", err)
	}
}

// TestApplyStagedParentNotWritable: the data directory's parent is not
// writable (a mount point at a root-owned path), and the swap must still
// succeed because it never writes outside the data directory.
func TestApplyStagedParentNotWritable(t *testing.T) {
	parent := t.TempDir()
	dataDir := filepath.Join(parent, "falco")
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
	svc := New(db, dataDir)
	svc.Options = fastOptions
	now := time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC)
	const pass = "correct horse battery staple"
	stageArchive(t, svc, pass, now)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(parent, 0o500); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chmod(parent, 0o700) }()

	applied, rollback, err := ApplyStaged(dataDir, now)
	if err != nil {
		t.Fatalf("ApplyStaged with read-only parent: %v", err)
	}
	if !applied {
		t.Fatal("restore did not apply with a read-only parent")
	}
	if filepath.Dir(rollback) != filepath.Join(dataDir, rollbackDirName) {
		t.Errorf("rollback at %s, want inside the data directory", rollback)
	}
	if _, err := os.Stat(filepath.Join(rollback, "falco.db")); err != nil {
		t.Errorf("rollback copy missing its database: %v", err)
	}
}

// TestApplyStagedKeepsEarlierRollbacks: a second restore must leave the first
// rollback copy in place (the rollback area is skipped when setting data
// aside), not nest or delete it.
func TestApplyStagedKeepsEarlierRollbacks(t *testing.T) {
	svc := testService(t)
	now := time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC)
	const pass = "correct horse battery staple"
	dataDir := filepath.Dir(svc.Dir())

	stageArchive(t, svc, pass, now)
	applied, first, err := ApplyStaged(dataDir, now)
	if err != nil || !applied {
		t.Fatalf("first apply = %v, %v", applied, err)
	}
	// New live data appears, then a second restore is staged and applied.
	if err := os.WriteFile(filepath.Join(dataDir, "gen2.txt"), []byte("gen2"), 0o600); err != nil {
		t.Fatal(err)
	}
	info, err := svc.Create(context.Background(), true, pass)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Stage(filepath.Join(svc.Dir(), info.Name), pass, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	applied, second, err := ApplyStaged(dataDir, now.Add(time.Minute))
	if err != nil || !applied {
		t.Fatalf("second apply = %v, %v", applied, err)
	}
	if first == second {
		t.Fatal("two applies produced the same rollback copy")
	}
	// The first rollback copy is still there, untouched.
	if data, err := os.ReadFile(filepath.Join(first, "falco.db")); err != nil {
		t.Errorf("first rollback copy lost: %v", err)
	} else if len(data) == 0 {
		t.Error("first rollback copy is empty")
	}
	// The second holds the data that was live between the two restores.
	if data, err := os.ReadFile(filepath.Join(second, "gen2.txt")); err != nil || string(data) != "gen2" {
		t.Errorf("second rollback copy = %q, %v; want gen2.txt", data, err)
	}
}
