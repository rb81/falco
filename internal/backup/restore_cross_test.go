//go:build linux

// Cross-device tests for the restore swap: the copy-then-delete fallback that
// runs when the data directory lives on its own filesystem (a mounted volume),
// which is what makes restores work there at all.
package backup

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestApplyStagedCrossDevice forces every move onto the copy-then-delete
// fallback, as happens when the data directory is its own filesystem, and
// checks the swap still completes with the right content on both sides.
func TestApplyStagedCrossDevice(t *testing.T) {
	svc := testService(t)
	now := time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC)
	const pass = "correct horse battery staple"
	stageArchive(t, svc, pass, now)
	// Mark the live database so the restored snapshot is distinguishable, then
	// close it: a real swap runs before the database is opened.
	if _, err := svc.db.ExecContext(context.Background(), `CREATE TABLE marker(y TEXT)`); err != nil {
		t.Fatal(err)
	}
	if err := svc.db.Close(); err != nil {
		t.Fatal(err)
	}
	dataDir := filepath.Dir(svc.Dir())

	real := osRename
	osRename = func(src, dst string) error { return syscall.EXDEV }
	t.Cleanup(func() { osRename = real })

	applied, err := ApplyStaged(dataDir, now)
	if err != nil {
		t.Fatal(err)
	}
	if !applied {
		t.Fatal("cross-device swap did not apply")
	}
	restored, err := os.ReadFile(filepath.Join(dataDir, "falco.db"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(restored), "marker") {
		t.Error("restored database contains the post-archive marker table")
	}
	if _, err := os.Stat(filepath.Join(dataDir, "keys", "master.key")); err != nil {
		t.Errorf("restored master key missing: %v", err)
	}
	// The rollback copy holds the previous data, copied across the boundary.
	parent := filepath.Dir(dataDir)
	entries, _ := os.ReadDir(parent)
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
	if _, err := os.Stat(filepath.Join(dataDir, stagingDirName)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("staging area still present: %v", err)
	}
}

// TestMovePathRealCrossDevice exercises the copy fallback against a real
// second filesystem (/dev/shm) when one is available.
func TestMovePathRealCrossDevice(t *testing.T) {
	if _, err := os.Stat("/dev/shm"); err != nil {
		t.Skip("no /dev/shm on this machine")
	}
	src := filepath.Join(t.TempDir(), "file.txt")
	if err := os.WriteFile(src, []byte("payload"), 0o600); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join("/dev/shm", fmt.Sprintf("falco-move-test-%d", os.Getpid()))
	defer func() { _ = os.Remove(dst) }()
	err := os.Rename(src, dst)
	if err == nil {
		_ = os.Remove(dst)
		t.Skip("temp dir and /dev/shm share a filesystem")
	}
	if !isCrossDevice(err) {
		t.Skipf("rename failed for an unexpected reason: %v", err)
	}
	// The failed rename left src in place and dst absent; run the fallback.
	if err := movePath(src, dst); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(dst)
	if err != nil || string(data) != "payload" {
		t.Errorf("copied file = %q, %v", data, err)
	}
	if _, err := os.Stat(src); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("source not removed after the cross-device move: %v", err)
	}
}
