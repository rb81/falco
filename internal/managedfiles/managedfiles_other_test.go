//go:build !linux

// These tests ensure unsupported platforms do not create storage.
package managedfiles

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// TestUnsupportedOpen fails closed without touching the application directory.
func TestUnsupportedOpen(t *testing.T) {
	base := t.TempDir()
	s, err := Open(base, Limits{8, 16, 32})
	if s != nil || !errors.Is(err, ErrUnsupported) {
		t.Fatalf("open: %v, %v", s, err)
	}

	if _, err := os.Stat(filepath.Join(base, "managed-files")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unexpected storage: %v", err)
	}
}

// TestUnsupportedCleanup refuses destructive operations on unsupported systems.
func TestUnsupportedCleanup(t *testing.T) {
	var s Store
	if n, done, err := s.CleanupRoot("root", 1); n != 0 || done || !errors.Is(err, ErrUnsupported) {
		t.Fatalf("cleanup: %d %v %v", n, done, err)
	}
	if err := s.RemoveRoot("root"); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("remove root: %v", err)
	}
}

// TestUnsupportedFileVersion refuses to inspect files without confinement support.
func TestUnsupportedFileVersion(t *testing.T) {
	var s Store
	if version, size, err := s.FileVersion("root", "file"); version != "" || size != 0 || !errors.Is(err, ErrUnsupported) {
		t.Fatalf("file version: %q %d %v", version, size, err)
	}
}
