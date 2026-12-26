// This file stages and applies restores. Staging verifies an archive and
// materializes it under the data directory while the app keeps running;
// applying swaps it in at startup, before the database is opened, and keeps
// the previous data as a rollback copy. Nothing is overwritten in place while
// the app runs.
package backup

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// stagingDirName is the directory inside the data directory that holds one
// staged restore.
const stagingDirName = "restore-staging"

// rollbackDirName is the directory inside the data directory that holds
// rollback copies of previous data. It lives inside the data directory so the
// swap never needs to write outside it: the parent of a mount-point data
// directory is often not writable, and cross-filesystem moves are slow.
const rollbackDirName = "restore-rollback"

// applyingMarker is the file the swap writes into the staging area while it
// runs, naming the rollback copy, the phase and the staged directory, so an
// interrupted swap can be undone deterministically at the next start.
const applyingMarker = ".applying"

// Swap phases recorded in the marker.
const (
	phaseSettingAside = "setting-aside"
	phaseApplying     = "applying"
)

// ErrRestoreRecovered marks a restore swap that failed after it began and was
// undone: the previous data is back in place and the staged restore still
// waits, so startup continues and the owner can retry deliberately.
var ErrRestoreRecovered = errors.New("restore apply failed; previous data restored, staged restore still waiting")

// Stage verifies the archive at archivePath and materializes it into the
// staging area, returning the staging directory. A previous staged restore is
// replaced only after the new one has verified, so a bad archive never
// destroys a good staged one. The swap itself happens at next startup
// (ApplyStaged), never while the app runs.
func (s *Service) Stage(archivePath, passphrase string, now time.Time) (string, error) {
	a, err := Open(archivePath, passphrase)
	if err != nil {
		return "", err
	}
	defer a.Close()
	root := filepath.Join(s.dataDir, stagingDirName)
	if err := os.MkdirAll(root, 0o700); err != nil {
		return "", fmt.Errorf("backup: create staging area: %w", err)
	}
	tmp, err := os.MkdirTemp(root, ".staging-*")
	if err != nil {
		return "", fmt.Errorf("backup: create staging directory: %w", err)
	}
	if err := a.Extract(tmp); err != nil {
		_ = os.RemoveAll(tmp)
		return "", err
	}
	if err := checkExtracted(tmp); err != nil {
		_ = os.RemoveAll(tmp)
		return "", err
	}
	// The new restore verified; only now may an older staged one be replaced.
	entries, err := os.ReadDir(root)
	if err != nil {
		_ = os.RemoveAll(tmp)
		return "", fmt.Errorf("backup: read staging area: %w", err)
	}
	for _, e := range entries {
		if e.IsDir() && !strings.HasPrefix(e.Name(), ".staging-") {
			if err := os.RemoveAll(filepath.Join(root, e.Name())); err != nil {
				_ = os.RemoveAll(tmp)
				return "", fmt.Errorf("backup: replace staged restore: %w", err)
			}
		}
	}
	final := filepath.Join(root, now.UTC().Format("20060102-150405"))
	if err := os.Rename(tmp, final); err != nil {
		_ = os.RemoveAll(tmp)
		return "", fmt.Errorf("backup: commit staged restore: %w", err)
	}
	return final, nil
}

// StagedRestore returns the name of the waiting staged restore, if any.
func (s *Service) StagedRestore() (string, bool) {
	entries, err := os.ReadDir(filepath.Join(s.dataDir, stagingDirName))
	if err != nil {
		return "", false
	}
	for _, e := range entries {
		if e.IsDir() && !strings.HasPrefix(e.Name(), ".staging-") {
			return e.Name(), true
		}
	}
	return "", false
}

// ApplyStaged swaps a staged restore into place at startup, before the app
// opens the data directory. It reports whether one was applied and, when it
// was, the rollback copy holding the previous data.
//
// The swap moves the CONTENTS of the data directory, never the directory
// itself, and the rollback copy lives inside the data directory
// (restore-rollback/), so the swap never writes outside it: a data directory
// that is a mount point cannot be renamed, its parent is often not writable,
// and every move then stays on one filesystem. Moves rename within one
// filesystem and copy-then-delete across boundaries (a nested mount inside
// the data directory).
//
// A marker in the staging area names the rollback copy and the phase while
// the swap runs, so an interrupted swap is undone deterministically at the
// next start and the staged restore is put back whole for a deliberate retry.
// Earlier rollback copies are left in place for the owner to delete by hand.
func ApplyStaged(dataDir string, now time.Time) (bool, string, error) {
	if dataDir == "" {
		return false, "", fmt.Errorf("%w: data directory required", ErrInvalid)
	}
	if _, err := os.Stat(dataDir); errors.Is(err, os.ErrNotExist) {
		return false, "", restoreRollback(dataDir)
	}
	recovered, err := recoverInterrupted(dataDir)
	if err != nil {
		return false, "", err
	}
	if recovered {
		// Start normally on the previous data; the staged restore waits for a
		// deliberate retry rather than looping on every boot.
		return false, "", nil
	}
	root := filepath.Join(dataDir, stagingDirName)
	entries, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return false, "", nil
	}
	if err != nil {
		return false, "", fmt.Errorf("backup: read staging area: %w", err)
	}
	var staged []string
	for _, e := range entries {
		if e.IsDir() && !strings.HasPrefix(e.Name(), ".staging-") {
			staged = append(staged, e.Name())
		}
	}
	if len(staged) == 0 {
		return false, "", nil
	}
	if len(staged) > 1 {
		return false, "", fmt.Errorf("backup: %d staged restores in %s; remove all but one", len(staged), root)
	}
	stagedPath := filepath.Join(root, staged[0])
	if err := checkExtracted(stagedPath); err != nil {
		return false, "", fmt.Errorf("backup: staged restore failed verification: %w", err)
	}
	rollback, err := swapIn(dataDir, stagedPath, now)
	if err != nil {
		// Undo the half-done swap so this start and the next find the previous
		// data whole; the marker drives the undo.
		recovered, rerr := recoverInterrupted(dataDir)
		if rerr != nil {
			return false, "", fmt.Errorf("backup: %v (and the undo failed: %v)", err, rerr)
		}
		if recovered {
			return false, "", fmt.Errorf("backup: %w: %v", ErrRestoreRecovered, err)
		}
		// The swap failed before anything moved; nothing to undo.
		return false, "", fmt.Errorf("backup: %w", err)
	}
	return true, rollback, nil
}

// swapIn moves the staged content into the data directory, keeping the
// previous content in a rollback copy inside the data directory, and returns
// that copy's path. The marker lets recoverInterrupted undo any interruption.
func swapIn(dataDir, stagedPath string, now time.Time) (string, error) {
	root := filepath.Join(dataDir, stagingDirName)
	rollbackRoot := filepath.Join(dataDir, rollbackDirName)
	if err := os.MkdirAll(rollbackRoot, 0o700); err != nil {
		return "", fmt.Errorf("create rollback area: %w", err)
	}
	rollback := uniqueSibling(rollbackRoot, now.UTC().Format("20060102-150405"))
	if err := os.Mkdir(rollback, 0o700); err != nil {
		return "", fmt.Errorf("create rollback copy: %w", err)
	}
	marker := filepath.Join(root, applyingMarker)
	rollbackRel := filepath.Join(rollbackDirName, filepath.Base(rollback))
	stagedName := filepath.Base(stagedPath)
	// Phase 1: set the current data aside into the rollback copy, leaving the
	// staging area and earlier rollback copies where they are.
	if err := writeMarker(marker, rollbackRel, phaseSettingAside, stagedName); err != nil {
		return "", fmt.Errorf("write apply marker: %w", err)
	}
	if err := moveChildren(dataDir, rollback, stagingDirName, rollbackDirName); err != nil {
		return "", fmt.Errorf("set aside current data: %w", err)
	}
	// Phase 2: move the staged content in. Both sides are inside the data
	// directory, so these are renames on one filesystem.
	if err := writeMarker(marker, rollbackRel, phaseApplying, stagedName); err != nil {
		return "", fmt.Errorf("write apply marker: %w", err)
	}
	if err := moveChildren(stagedPath, dataDir); err != nil {
		return "", fmt.Errorf("apply staged restore: %w", err)
	}
	_ = os.RemoveAll(stagedPath)
	_ = os.Remove(marker)
	if entries, err := os.ReadDir(root); err == nil && len(entries) == 0 {
		_ = os.Remove(root)
	}
	return rollback, nil
}

// recoverInterrupted undoes a swap that was interrupted mid-way, using the
// marker left in the staging area, and reports whether it recovered anything.
// The staged restore is put back whole so the owner can retry deliberately.
func recoverInterrupted(dataDir string) (bool, error) {
	root := filepath.Join(dataDir, stagingDirName)
	marker := filepath.Join(root, applyingMarker)
	data, err := os.ReadFile(marker)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("backup: read apply marker: %w", err)
	}
	parts := strings.Fields(string(data))
	if len(parts) != 3 {
		return false, fmt.Errorf("backup: apply marker %s is unreadable; resolve the swap by hand", marker)
	}
	rollback := filepath.Join(dataDir, parts[0])
	stagedPath := filepath.Join(root, parts[2])
	if _, err := os.Stat(rollback); err != nil {
		return false, fmt.Errorf("backup: interrupted restore: rollback copy %s is missing; resolve by hand", rollback)
	}
	switch parts[1] {
	case phaseSettingAside:
		// Old content was moving out to the rollback copy; move it back. A
		// child that still exists in the data directory is the original of an
		// interrupted copy, so the partial copy in the rollback is dropped.
		if err := moveChildrenBack(rollback, dataDir); err != nil {
			return false, fmt.Errorf("backup: undo set-aside: %w", err)
		}
	case phaseApplying:
		// New content was moving in. Move it back into the staged directory,
		// then move the old content back from the rollback copy. The staging
		// area and the rollback area itself stay where they are.
		if _, err := os.Stat(stagedPath); err != nil {
			return false, fmt.Errorf("backup: interrupted restore: staged directory %s is missing; resolve by hand", stagedPath)
		}
		if err := moveChildren(dataDir, stagedPath, stagingDirName, rollbackDirName); err != nil {
			return false, fmt.Errorf("backup: undo apply: %w", err)
		}
		if err := moveChildren(rollback, dataDir); err != nil {
			return false, fmt.Errorf("backup: undo set-aside: %w", err)
		}
	default:
		return false, fmt.Errorf("backup: apply marker %s names an unknown phase; resolve the swap by hand", marker)
	}
	if err := os.RemoveAll(rollback); err != nil {
		return false, fmt.Errorf("backup: remove rollback copy: %w", err)
	}
	if err := os.Remove(marker); err != nil {
		return false, fmt.Errorf("backup: remove apply marker: %w", err)
	}
	return true, nil
}

// osRename is the rename movePath uses; tests replace it to force the
// cross-device fallback.
var osRename = os.Rename

// movePath moves src to dst, renaming when both share a filesystem and
// copying then deleting when the rename crosses one (a nested mount inside
// the data directory).
func movePath(src, dst string) error {
	if err := osRename(src, dst); err == nil {
		return nil
	} else if !isCrossDevice(err) {
		return err
	}
	return copyThenRemove(src, dst)
}

// moveChildren moves every child of src into dst, skipping the named children
// (the staging and rollback areas stay put while the data directory moves).
func moveChildren(src, dst string, skip ...string) error {
	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	for _, e := range entries {
		skipped := false
		for _, s := range skip {
			if e.Name() == s {
				skipped = true
				break
			}
		}
		if skipped {
			continue
		}
		if err := movePath(filepath.Join(src, e.Name()), filepath.Join(dst, e.Name())); err != nil {
			return err
		}
	}
	return nil
}

// moveChildrenBack moves every child of src back into dst, dropping a src
// child whose destination already exists: that destination is the original of
// an interrupted copy and stays authoritative over the partial copy.
func moveChildrenBack(src, dst string) error {
	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	for _, e := range entries {
		from := filepath.Join(src, e.Name())
		to := filepath.Join(dst, e.Name())
		if _, err := os.Stat(to); err == nil {
			if err := os.RemoveAll(from); err != nil {
				return err
			}
			continue
		}
		if err := movePath(from, to); err != nil {
			return err
		}
	}
	return nil
}

// copyThenRemove copies src (a file or a directory tree) to dst with its
// permissions and removes src afterwards. Used when a rename would cross
// filesystems.
func copyThenRemove(src, dst string) error {
	info, err := os.Stat(src)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		if err := copyFile(src, dst, info.Mode()); err != nil {
			return err
		}
		return os.Remove(src)
	}
	if err := os.Mkdir(dst, info.Mode().Perm()); err != nil {
		return err
	}
	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if err := copyThenRemove(filepath.Join(src, e.Name()), filepath.Join(dst, e.Name())); err != nil {
			return err
		}
	}
	return os.Remove(src)
}

// copyFile copies one file to dst (which must not exist) with the given
// permissions, removing the partial destination on failure.
func copyFile(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode.Perm())
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		_ = os.Remove(dst)
		return err
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(dst)
		return err
	}
	return nil
}

// writeMarker records the rollback copy, phase and staged directory so an
// interrupted swap can be undone; the rename makes the write atomic.
func writeMarker(path, rollbackRel, phase, stagedName string) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(rollbackRel+" "+phase+" "+stagedName), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// uniqueSibling returns a path in parent that does not exist yet, adding a
// numeric suffix to name when it does.
func uniqueSibling(parent, name string) string {
	for i := 1; ; i++ {
		candidate := name
		if i > 1 {
			candidate = fmt.Sprintf("%s-%d", name, i)
		}
		path := filepath.Join(parent, candidate)
		if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
			return path
		}
	}
}

// restoreRollback moves the single sibling rollback copy back into place when
// the data directory is missing (an interrupted swap of an older version that
// kept rollback copies next to the data directory). Zero or several copies are
// left for the owner to resolve by hand.
func restoreRollback(dataDir string) error {
	parent := filepath.Dir(dataDir)
	base := filepath.Base(dataDir)
	entries, err := os.ReadDir(parent)
	if err != nil {
		return nil
	}
	var matches []string
	for _, e := range entries {
		if e.IsDir() && strings.HasPrefix(e.Name(), base+".pre-restore-") {
			matches = append(matches, e.Name())
		}
	}
	if len(matches) != 1 {
		return nil
	}
	if err := os.Rename(filepath.Join(parent, matches[0]), dataDir); err != nil {
		return fmt.Errorf("backup: recover rollback copy: %w", err)
	}
	return nil
}
