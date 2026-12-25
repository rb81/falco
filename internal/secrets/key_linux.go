// This file manages the local encryption key on Linux filesystems.
package secrets

import (
	"crypto/rand"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

// checkPlatform confirms that the Linux key implementation is available.
func checkPlatform() error {
	return nil
}

// keyDirectory opens an owner-only key directory without following its final symlink.
func keyDirectory(path string) (*os.File, string, error) {
	if strings.TrimSpace(path) == "" || strings.ContainsRune(path, 0) || path == "." || path == ".." {
		return nil, "", fmt.Errorf("%w: key path", ErrInvalid)
	}
	dir, name := filepath.Split(path)
	if name == "" || name == "." || name == ".." {
		return nil, "", fmt.Errorf("%w: key path", ErrInvalid)
	}
	if dir == "" {
		dir = "."
	}
	dir = filepath.Clean(dir)
	fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, "", fmt.Errorf("open key directory: %w", err)
	}
	f := os.NewFile(uintptr(fd), dir)
	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil {
		f.Close()
		return nil, "", fmt.Errorf("inspect key directory: %w", err)
	}
	if stat.Uid != uint32(os.Geteuid()) || stat.Mode&07777 != 0700 {
		f.Close()
		return nil, "", fmt.Errorf("key directory must be owned by the service user and have mode 0700")
	}
	return f, name, nil
}

// createKey exclusively creates and syncs a key without replacing existing files.
func createKey(path string) ([]byte, error) {
	dir, name, err := keyDirectory(path)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	key := make([]byte, keySize)
	if _, err := rand.Read(key); err != nil {
		return nil, fmt.Errorf("generate secret key: %w", err)
	}
	fd, err := unix.Openat(int(dir.Fd()), name, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0600)
	if err != nil {
		return nil, fmt.Errorf("create secret key: %w", err)
	}
	f := os.NewFile(uintptr(fd), name)
	if err := f.Chmod(0600); err != nil {
		f.Close()
		return nil, fmt.Errorf("restrict secret key: %w", err)
	}
	if _, err := f.Write(key); err != nil {
		f.Close()
		return nil, fmt.Errorf("write secret key: %w", err)
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return nil, fmt.Errorf("sync secret key: %w", err)
	}
	if err := f.Close(); err != nil {
		return nil, fmt.Errorf("close secret key: %w", err)
	}
	if err := dir.Sync(); err != nil {
		return nil, fmt.Errorf("sync key directory: %w", err)
	}
	return key, nil
}

// ReadKeyFile returns the key at path after the same strict checks Open
// applies: an owner-only regular file of the expected size without hard links,
// inside an owner-only directory whose final component is not a symlink. Other
// packages (the backup archive) read the master key through it so the checks
// stay in one place.
func ReadKeyFile(path string) ([]byte, error) {
	if err := checkPlatform(); err != nil {
		return nil, err
	}
	return readKey(path)
}

// readKey rejects links, special files, wrong ownership, permissions and length.
func readKey(path string) ([]byte, error) {
	dir, name, err := keyDirectory(path)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	fd, err := unix.Openat(int(dir.Fd()), name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("open secret key: %w", err)
	}
	f := os.NewFile(uintptr(fd), name)
	defer f.Close()
	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil {
		return nil, fmt.Errorf("inspect secret key: %w", err)
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFREG || stat.Mode&07777 != 0600 ||
		stat.Uid != uint32(os.Geteuid()) || stat.Nlink != 1 || stat.Size != keySize {
		return nil, fmt.Errorf("secret key must be an owner-only regular file of the expected size without hard links")
	}
	key := make([]byte, keySize)
	if _, err := io.ReadFull(f, key); err != nil {
		return nil, fmt.Errorf("read secret key: %w", err)
	}
	return key, nil
}
