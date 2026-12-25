//go:build linux

// This file manages the scheduled-backup passphrase file on Linux with the
// same strictness the secrets package applies to the master key: an
// owner-only directory whose final component is not a symlink, and an
// owner-only regular file without hard links.
package backup

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

// maxPassphraseFileBytes bounds the passphrase file so a corrupted or hostile
// file cannot make a read unbounded.
const maxPassphraseFileBytes = 4096

// passphraseDirectory opens the owner-only keys directory without following
// its final symlink.
func passphraseDirectory(path string) (*os.File, string, error) {
	if strings.TrimSpace(path) == "" || strings.ContainsRune(path, 0) || path == "." || path == ".." {
		return nil, "", fmt.Errorf("%w: passphrase path", ErrInvalid)
	}
	dir, name := filepath.Split(path)
	if name == "" || name == "." || name == ".." {
		return nil, "", fmt.Errorf("%w: passphrase path", ErrInvalid)
	}
	if dir == "" {
		dir = "."
	}
	dir = filepath.Clean(dir)
	fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, "", fmt.Errorf("open passphrase directory: %w", err)
	}
	f := os.NewFile(uintptr(fd), dir)
	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil {
		f.Close()
		return nil, "", fmt.Errorf("inspect passphrase directory: %w", err)
	}
	if stat.Uid != uint32(os.Geteuid()) || stat.Mode&07777 != 0700 {
		f.Close()
		return nil, "", fmt.Errorf("passphrase directory must be owned by the service user and have mode 0700")
	}
	return f, name, nil
}

// writePassphraseFile creates or replaces the passphrase file with mode 0600,
// syncing file and directory. It never follows a symlink at the final component.
func writePassphraseFile(path, passphrase string) error {
	dir, name, err := passphraseDirectory(path)
	if err != nil {
		return err
	}
	defer dir.Close()
	fd, err := unix.Openat(int(dir.Fd()), name, unix.O_WRONLY|unix.O_CREAT|unix.O_TRUNC|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0600)
	if err != nil {
		return fmt.Errorf("open passphrase file: %w", err)
	}
	f := os.NewFile(uintptr(fd), name)
	if err := f.Chmod(0600); err != nil {
		f.Close()
		return fmt.Errorf("restrict passphrase file: %w", err)
	}
	if _, err := io.WriteString(f, passphrase); err != nil {
		f.Close()
		return fmt.Errorf("write passphrase file: %w", err)
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return fmt.Errorf("sync passphrase file: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close passphrase file: %w", err)
	}
	if err := dir.Sync(); err != nil {
		return fmt.Errorf("sync passphrase directory: %w", err)
	}
	return nil
}

// readPassphraseFile reads the passphrase, rejecting links, special files,
// wrong ownership, permissions and size.
func readPassphraseFile(path string) (string, error) {
	dir, name, err := passphraseDirectory(path)
	if err != nil {
		return "", err
	}
	defer dir.Close()
	fd, err := unix.Openat(int(dir.Fd()), name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return "", fmt.Errorf("open passphrase file: %w", err)
	}
	f := os.NewFile(uintptr(fd), name)
	defer f.Close()
	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil {
		return "", fmt.Errorf("inspect passphrase file: %w", err)
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFREG || stat.Mode&07777 != 0600 ||
		stat.Uid != uint32(os.Geteuid()) || stat.Nlink != 1 ||
		stat.Size < 1 || stat.Size > maxPassphraseFileBytes {
		return "", fmt.Errorf("passphrase file must be an owner-only regular file of a sane size without hard links")
	}
	buf := make([]byte, stat.Size)
	if _, err := io.ReadFull(f, buf); err != nil {
		return "", fmt.Errorf("read passphrase file: %w", err)
	}
	return string(buf), nil
}

// removePassphraseFile deletes the passphrase file, refusing a symlinked path.
func removePassphraseFile(path string) error {
	dir, name, err := passphraseDirectory(path)
	if err != nil {
		return err
	}
	defer dir.Close()
	if err := unix.Unlinkat(int(dir.Fd()), name, 0); err != nil {
		return fmt.Errorf("remove passphrase file: %w", err)
	}
	return dir.Sync()
}
