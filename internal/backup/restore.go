// This file stages and applies restores. Staging verifies an archive and
// materializes it under the data directory while the app keeps running;
// applying swaps it in at startup, before the database is opened, and keeps
// the previous data directory as a rollback copy. Nothing is overwritten in
// place while the app runs.
package backup

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// stagingDirName is the directory inside the data directory that holds one
// staged restore.
const stagingDirName = "restore-staging"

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
// opens the data directory, and reports whether one was applied. The previous
// data directory is kept as a sibling "<data>.pre-restore-<time>" rollback
// copy. If the data directory is missing but exactly one rollback copy exists
// (an interrupted swap), it is moved back. A staged restore that fails its
// integrity check is refused and left for the owner to inspect.
func ApplyStaged(dataDir string, now time.Time) (bool, error) {
	if dataDir == "" {
		return false, fmt.Errorf("%w: data directory required", ErrInvalid)
	}
	if _, err := os.Stat(dataDir); errors.Is(err, os.ErrNotExist) {
		return false, restoreRollback(dataDir)
	}
	root := filepath.Join(dataDir, stagingDirName)
	entries, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("backup: read staging area: %w", err)
	}
	var staged []string
	for _, e := range entries {
		if e.IsDir() && !strings.HasPrefix(e.Name(), ".staging-") {
			staged = append(staged, e.Name())
		}
	}
	if len(staged) == 0 {
		return false, nil
	}
	if len(staged) > 1 {
		return false, fmt.Errorf("backup: %d staged restores in %s; remove all but one", len(staged), root)
	}
	stagedPath := filepath.Join(root, staged[0])
	if err := checkExtracted(stagedPath); err != nil {
		return false, fmt.Errorf("backup: staged restore failed verification: %w", err)
	}
	parent := filepath.Dir(dataDir)
	base := filepath.Base(dataDir)
	moved := uniqueSibling(parent, base+".restore-new")
	rollback := uniqueSibling(parent, base+".pre-restore-"+now.UTC().Format("20060102-150405"))
	if err := os.Rename(stagedPath, moved); err != nil {
		return false, fmt.Errorf("backup: move staged restore: %w", err)
	}
	if err := os.Rename(dataDir, rollback); err != nil {
		_ = os.Rename(moved, stagedPath)
		return false, fmt.Errorf("backup: set aside current data: %w", err)
	}
	if err := os.Rename(moved, dataDir); err != nil {
		// Put the old directory back so the next start still finds it.
		_ = os.Rename(rollback, dataDir)
		_ = os.Rename(moved, stagedPath)
		return false, fmt.Errorf("backup: apply staged restore: %w", err)
	}
	// The empty staging root travelled into the rollback copy; drop it there.
	_ = os.RemoveAll(filepath.Join(rollback, stagingDirName))
	return true, nil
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

// restoreRollback moves the single rollback copy back into place when the data
// directory is missing (an interrupted swap). Zero or several copies are left
// for the owner to resolve by hand.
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
