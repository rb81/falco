//go:build linux

// Linux operations use rooted handles and kernel-enforced path resolution.
package managedfiles

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"golang.org/x/sys/unix"
)

const (
	maxPath    = 4096
	maxSegment = 255
	maxDepth   = 32
	maxEntries = 10000
	maxFile    = 50 << 20
	maxPage    = (16 << 10) + 4
)

// Store owns the open managed directory and serializes its operations.
type Store struct {
	mu     sync.Mutex
	root   *os.Root
	dir    *os.File
	limits Limits
	closed bool
}

// Open opens the managed directory below a trusted application data directory.
// The caller must prevent non-cooperating processes from modifying this directory.
func Open(dataDir string, limits Limits) (*Store, error) {
	if limits.FileBytes <= 0 || limits.FileBytes > maxFile || limits.RootBytes < limits.FileBytes || limits.GlobalBytes < limits.RootBytes {
		return nil, ErrInvalid
	}
	data, err := os.OpenRoot(dataDir)
	if err != nil {
		return nil, mapError(err)
	}
	defer data.Close()
	if err := data.Mkdir("managed-files", 0700); err != nil && !errors.Is(err, fs.ErrExist) {
		return nil, mapError(err)
	}
	base, err := data.Open(".")
	if err != nil {
		return nil, mapError(err)
	}
	defer base.Close()
	dir, err := openAt(base, "managed-files", unix.O_RDONLY|unix.O_DIRECTORY, 0)
	if err != nil {
		return nil, err
	}
	root, err := data.OpenRoot("managed-files")
	if err != nil {
		dir.Close()
		return nil, mapError(err)
	}
	a, err1 := dir.Stat()
	b, err2 := root.Stat(".")
	if err1 != nil || err2 != nil || !os.SameFile(a, b) {
		dir.Close()
		root.Close()
		return nil, ErrUnsafe
	}
	if err := unix.Flock(int(dir.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		dir.Close()
		root.Close()
		if errors.Is(err, unix.EWOULDBLOCK) || errors.Is(err, unix.EAGAIN) {
			return nil, ErrInUse
		}
		return nil, ErrIO
	}
	return &Store{root: root, dir: dir, limits: limits}, nil
}

// Close releases the directory handles without deleting any data.
func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	err1 := s.dir.Close()
	err2 := s.root.Close()
	if err1 != nil || err2 != nil {
		return ErrIO
	}
	return nil
}

// CreateRoot creates a private root and returns its random opaque identifier.
func (s *Store) CreateRoot() (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return "", ErrIO
	}
	if _, _, err := s.usage(""); err != nil {
		return "", err
	}
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return "", ErrIO
	}
	name := hex.EncodeToString(id[:])
	if err := unix.Mkdirat(int(s.dir.Fd()), name, 0700); err != nil {
		return "", mapError(err)
	}
	return name, nil
}

// Mkdir creates one directory; its parent must already exist.
func (s *Store) Mkdir(id, name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !validPath(name) {
		return ErrInvalid
	}
	root, err := s.openRoot(id)
	if err != nil {
		return err
	}
	defer root.Close()
	// Refuse additions when a complete, bounded usage scan is not possible.
	if _, _, err := s.usage(id); err != nil {
		return err
	}
	parent, leaf, err := openParent(root, name)
	if err != nil {
		return err
	}
	defer parent.Close()
	return mapError(unix.Mkdirat(int(parent.Fd()), leaf, 0700))
}

// CreateFile atomically creates a file without overwriting an existing entry.
func (s *Store) CreateFile(id, name string, data []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.writeFile(id, name, data, "", false)
}

// ReplaceFile atomically replaces a regular file matching its content version.
func (s *Store) ReplaceFile(id, name string, data []byte, version string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !validVersion(version) {
		return ErrInvalid
	}
	return s.writeFile(id, name, data, version, true)
}

// writeFile checks quotas, stages an unnamed inode and publishes it atomically.
func (s *Store) writeFile(id, name string, data []byte, version string, replace bool) error {
	if !validPath(name) {
		return ErrInvalid
	}
	if int64(len(data)) > s.limits.FileBytes {
		return ErrLimit
	}
	root, err := s.openRoot(id)
	if err != nil {
		return err
	}
	defer root.Close()
	local, global, err := s.usage(id)
	if err != nil {
		return err
	}
	if int64(len(data)) > s.limits.RootBytes-local || int64(len(data)) > s.limits.GlobalBytes-global {
		return ErrLimit
	}
	parent, leaf, err := openParent(root, name)
	if err != nil {
		return err
	}
	defer parent.Close()
	if replace {
		if err := s.matchVersion(parent, leaf, version); err != nil {
			return err
		}
	}
	fd, err := unix.Openat(int(parent.Fd()), ".", unix.O_TMPFILE|unix.O_RDWR|unix.O_CLOEXEC, 0600)
	if err != nil {
		if errors.Is(err, unix.EOPNOTSUPP) || errors.Is(err, unix.EINVAL) || errors.Is(err, unix.EISDIR) {
			return ErrUnsupported
		}
		return ErrIO
	}
	f := os.NewFile(uintptr(fd), "staged")
	n, writeErr := f.Write(data)
	if writeErr != nil || n != len(data) || f.Sync() != nil {
		f.Close()
		return ErrIO
	}
	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		f.Close()
		return ErrIO
	}
	temp := ".managed-stage-" + hex.EncodeToString(random[:])
	proc := "/proc/self/fd/" + strconv.FormatUint(uint64(f.Fd()), 10)
	err = unix.Linkat(unix.AT_FDCWD, proc, int(parent.Fd()), temp, unix.AT_SYMLINK_FOLLOW)
	closeErr := f.Close()
	if err != nil {
		if errors.Is(err, unix.ENOENT) || errors.Is(err, unix.EOPNOTSUPP) || errors.Is(err, unix.EPERM) {
			return ErrUnsupported
		}
		return mapError(err)
	}
	if closeErr != nil {
		_ = unix.Unlinkat(int(parent.Fd()), temp, 0)
		return ErrIO
	}
	flags := uint(unix.RENAME_NOREPLACE)
	if replace {
		flags = 0
	}
	err = unix.Renameat2(int(parent.Fd()), temp, int(parent.Fd()), leaf, flags)
	if err != nil {
		if unix.Unlinkat(int(parent.Fd()), temp, 0) != nil {
			return ErrIO
		}
		return mapError(err)
	}
	return nil
}

// ReadFile reads a regular file completely, refusing files over the file limit.
func (s *Store) ReadFile(id, name string) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !validPath(name) {
		return nil, ErrInvalid
	}
	root, err := s.openRoot(id)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	f, err := openRegular(root, name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if _, err := regularSize(f); err != nil {
		return nil, err
	}
	data, err := io.ReadAll(io.LimitReader(f, s.limits.FileBytes+1))
	if err != nil {
		return nil, ErrIO
	}
	if int64(len(data)) > s.limits.FileBytes {
		return nil, ErrLimit
	}
	if _, err := regularSize(f); err != nil {
		return nil, err
	}
	return data, nil
}

// FileVersion hashes one bounded regular file without reading a throwaway page.
// Callers must exclude other writers across listing, hashing and reference issuance.
func (s *Store) FileVersion(id, name string) (string, int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !validPath(name) {
		return "", 0, ErrInvalid
	}
	root, err := s.openRoot(id)
	if err != nil {
		return "", 0, err
	}
	defer root.Close()
	f, err := openRegular(root, name)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	return s.hashFile(f)
}

// ReadPage reads a byte range after checking the whole-file version twice.
// A continuation must supply the version from the preceding page.
func (s *Store) ReadPage(id, name string, offset int64, length int, version string) (Page, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !validPath(name) || offset < 0 || length < 1 || length > maxPage ||
		(offset > 0 && version == "") || (version != "" && !validVersion(version)) {
		return Page{}, ErrInvalid
	}
	root, err := s.openRoot(id)
	if err != nil {
		return Page{}, err
	}
	defer root.Close()
	f, err := openRegular(root, name)
	if err != nil {
		return Page{}, err
	}
	defer f.Close()
	current, size, err := s.hashFile(f)
	if err != nil {
		return Page{}, err
	}
	if version != "" && version != current {
		return Page{}, ErrConflict
	}
	if offset > size {
		return Page{}, ErrInvalid
	}
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return Page{}, ErrIO
	}
	remaining := size - offset
	if remaining > int64(length) {
		remaining = int64(length)
	}
	data := make([]byte, int(remaining))
	if _, err := io.ReadFull(f, data); err != nil {
		return Page{}, ErrConflict
	}
	after, afterSize, err := s.hashFile(f)
	if err != nil {
		return Page{}, err
	}
	if after != current || afterSize != size {
		return Page{}, ErrConflict
	}
	next := offset + remaining
	return Page{Data: data, Version: current, NextOffset: next, EOF: next == size}, nil
}

// MoveFile moves one version-matched file within a root, without overwriting.
func (s *Store) MoveFile(id, from, to, version string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !validPath(from) || !validPath(to) || !validVersion(version) {
		return ErrInvalid
	}
	root, err := s.openRoot(id)
	if err != nil {
		return err
	}
	defer root.Close()
	src, old, err := openParent(root, from)
	if err != nil {
		return err
	}
	defer src.Close()
	dst, newName, err := openParent(root, to)
	if err != nil {
		return err
	}
	defer dst.Close()
	if err := s.matchVersion(src, old, version); err != nil {
		return err
	}
	return mapError(unix.Renameat2(int(src.Fd()), old, int(dst.Fd()), newName, unix.RENAME_NOREPLACE))
}

// DeleteFile removes one explicitly named, version-matched regular file.
func (s *Store) DeleteFile(id, name, version string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !validPath(name) || !validVersion(version) {
		return ErrInvalid
	}
	root, err := s.openRoot(id)
	if err != nil {
		return err
	}
	defer root.Close()
	parent, leaf, err := openParent(root, name)
	if err != nil {
		return err
	}
	defer parent.Close()
	if err := s.matchVersion(parent, leaf, version); err != nil {
		return err
	}
	return mapError(unix.Unlinkat(int(parent.Fd()), leaf, 0))
}

// RemoveDir removes an explicitly named empty directory, never recursively.
func (s *Store) RemoveDir(id, name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !validPath(name) {
		return ErrInvalid
	}
	root, err := s.openRoot(id)
	if err != nil {
		return err
	}
	defer root.Close()
	parent, leaf, err := openParent(root, name)
	if err != nil {
		return err
	}
	defer parent.Close()
	dir, err := openAt(parent, leaf, unix.O_RDONLY|unix.O_DIRECTORY, 0)
	if err != nil {
		return err
	}
	dir.Close()
	if err := unix.Unlinkat(int(parent.Fd()), leaf, unix.AT_REMOVEDIR); errors.Is(err, unix.ENOTEMPTY) || errors.Is(err, unix.EEXIST) {
		return ErrConflict
	} else {
		return mapError(err)
	}
}

// CleanupRoot removes at most limit entries from a caller-authorized detached
// root, leaving the root itself intact. The count includes partial progress
// when an error occurs; done means the root was observed empty.
func (s *Store) CleanupRoot(id string, limit int) (removed int, done bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if limit < 1 || limit > MaxCleanupEntries {
		return 0, false, ErrInvalid
	}
	root, err := s.openRoot(id)
	if err != nil {
		return 0, false, err
	}
	defer root.Close()
	for removed < limit {
		empty, err := cleanupOne(root, 0, 0)
		if err != nil {
			return removed, false, err
		}
		if empty {
			return removed, true, nil
		}
		removed++
	}
	return removed, false, nil
}

// cleanupOne removes one leaf without following links or crossing mounts.
func cleanupOne(dir *os.File, depth, prefixLen int) (bool, error) {
	current, err := openAt(dir, ".", unix.O_RDONLY|unix.O_DIRECTORY, 0)
	if err != nil {
		return false, err
	}
	defer current.Close()
	entries, err := current.ReadDir(1)
	if err != nil && err != io.EOF {
		return false, ErrIO
	}
	if len(entries) == 0 {
		return true, nil
	}
	name := entries[0].Name()
	length := prefixLen + len(name)
	if depth > 0 {
		length++
	}
	if !validSegment(name) || depth >= maxDepth || length > maxPath {
		return false, ErrUnsafe
	}
	entry, err := openAt(current, name, unix.O_PATH, 0)
	if err != nil {
		return false, err
	}
	defer entry.Close()
	var st unix.Stat_t
	if err := unix.Fstat(int(entry.Fd()), &st); err != nil {
		return false, ErrIO
	}
	switch st.Mode & unix.S_IFMT {
	case unix.S_IFREG:
		if st.Nlink != 1 || st.Size < 0 {
			return false, ErrUnsafe
		}
		return false, mapError(unix.Unlinkat(int(current.Fd()), name, 0))
	case unix.S_IFDIR:
		child, err := openAt(current, name, unix.O_RDONLY|unix.O_DIRECTORY, 0)
		if err != nil {
			return false, err
		}
		defer child.Close()
		empty, err := cleanupOne(child, depth+1, length)
		if err != nil || !empty {
			return false, err
		}
		err = unix.Unlinkat(int(current.Fd()), name, unix.AT_REMOVEDIR)
		if errors.Is(err, unix.ENOTEMPTY) || errors.Is(err, unix.EEXIST) {
			return false, ErrConflict
		}
		return false, mapError(err)
	default:
		return false, ErrUnsafe
	}
}

// RemoveRoot removes only an empty, caller-authorized root.
func (s *Store) RemoveRoot(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	root, err := s.openRoot(id)
	if err != nil {
		return err
	}
	defer root.Close()
	err = unix.Unlinkat(int(s.dir.Fd()), id, unix.AT_REMOVEDIR)
	if errors.Is(err, unix.ENOTEMPTY) || errors.Is(err, unix.EEXIST) {
		return ErrConflict
	}
	return mapError(err)
}

// List returns at most limit immediate entries and reports whether more exist.
// The empty name selects the root; listing is not ordered or paginated.
func (s *Store) List(id, name string, limit int) ([]Entry, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if (name != "" && !validPath(name)) || limit < 1 || limit > 100 {
		return nil, false, ErrInvalid
	}
	root, err := s.openRoot(id)
	if err != nil {
		return nil, false, err
	}
	defer root.Close()
	path := name
	if path == "" {
		path = "."
	}
	dir, err := openAt(root, path, unix.O_RDONLY|unix.O_DIRECTORY, 0)
	if err != nil {
		return nil, false, err
	}
	defer dir.Close()
	entries, err := dir.ReadDir(limit + 1)
	if err != nil && err != io.EOF {
		return nil, false, ErrIO
	}
	more := len(entries) > limit
	if more {
		entries = entries[:limit]
	}
	out := make([]Entry, 0, len(entries))
	for _, entry := range entries {
		if !validSegment(entry.Name()) {
			return nil, false, ErrUnsafe
		}
		var st unix.Stat_t
		if err := unix.Fstatat(int(dir.Fd()), entry.Name(), &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			return nil, false, mapError(err)
		}
		switch st.Mode & unix.S_IFMT {
		case unix.S_IFDIR:
			out = append(out, Entry{Name: entry.Name(), IsDir: true})
		case unix.S_IFREG:
			if st.Nlink != 1 {
				return nil, false, ErrUnsafe
			}
			out = append(out, Entry{Name: entry.Name(), Size: st.Size})
		default:
			return nil, false, ErrUnsafe
		}
	}
	return out, more, nil
}

// ListPage returns one ordered page of immediate entries after the given name.
// The empty directory selects the root and an empty cursor starts at the first
// entry.
func (s *Store) ListPage(id, directory, after string, limit int) ([]Entry, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if (directory != "" && !validPath(directory)) || (after != "" && !validSegment(after)) ||
		limit < 1 || limit > 100 {
		return nil, false, ErrInvalid
	}
	root, err := s.openRoot(id)
	if err != nil {
		return nil, false, err
	}
	defer root.Close()
	path := directory
	if path == "" {
		path = "."
	}
	dir, err := openAt(root, path, unix.O_RDONLY|unix.O_DIRECTORY, 0)
	if err != nil {
		return nil, false, err
	}
	defer dir.Close()
	entries, err := dir.ReadDir(maxEntries + 1)
	if err != nil && err != io.EOF {
		return nil, false, ErrIO
	}
	if len(entries) > maxEntries {
		return nil, false, ErrLimit
	}
	slices.SortFunc(entries, func(a, b os.DirEntry) int {
		return strings.Compare(a.Name(), b.Name())
	})
	start := sort.Search(len(entries), func(i int) bool { return entries[i].Name() > after })
	end := start + limit
	more := end < len(entries)
	if end > len(entries) {
		end = len(entries)
	}
	out := make([]Entry, 0, end-start)
	for _, entry := range entries[start:end] {
		if !validSegment(entry.Name()) {
			return nil, false, ErrUnsafe
		}
		var st unix.Stat_t
		if err := unix.Fstatat(int(dir.Fd()), entry.Name(), &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			return nil, false, mapError(err)
		}
		switch st.Mode & unix.S_IFMT {
		case unix.S_IFDIR:
			out = append(out, Entry{Name: entry.Name(), IsDir: true})
		case unix.S_IFREG:
			if st.Nlink != 1 {
				return nil, false, ErrUnsafe
			}
			out = append(out, Entry{Name: entry.Name(), Size: st.Size})
		default:
			return nil, false, ErrUnsafe
		}
	}
	return out, more, nil
}

// openRoot resolves only a well-formed opaque identifier beneath the manager.
func (s *Store) openRoot(id string) (*os.File, error) {
	if s.closed {
		return nil, ErrIO
	}
	if len(id) != 32 || strings.Trim(id, "0123456789abcdef") != "" {
		return nil, ErrInvalid
	}
	return openAt(s.dir, id, unix.O_RDONLY|unix.O_DIRECTORY, 0)
}

// openAt uses kernel-enforced no-symlink, no-mount traversal beneath a handle.
func openAt(dir *os.File, path string, flags int, mode uint64) (*os.File, error) {
	how := &unix.OpenHow{Flags: uint64(flags | unix.O_CLOEXEC | unix.O_NOFOLLOW), Mode: mode,
		Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_XDEV}
	fd, err := unix.Openat2(int(dir.Fd()), path, how)
	if err != nil {
		return nil, mapError(err)
	}
	return os.NewFile(uintptr(fd), path), nil
}

// openParent opens the parent directory without resolving symbolic links.
func openParent(root *os.File, name string) (*os.File, string, error) {
	parent, leaf, found := strings.Cut(name, "/")
	if !found {
		dir, err := openAt(root, ".", unix.O_RDONLY|unix.O_DIRECTORY, 0)
		return dir, name, err
	}
	i := strings.LastIndexByte(name, '/')
	parent, leaf = name[:i], name[i+1:]
	dir, err := openAt(root, parent, unix.O_RDONLY|unix.O_DIRECTORY, 0)
	return dir, leaf, err
}

// validPath accepts only portable bounded relative paths.
func validPath(name string) bool {
	if len(name) == 0 || len(name) > maxPath || !utf8.ValidString(name) {
		return false
	}
	parts := strings.Split(name, "/")
	if len(parts) > maxDepth {
		return false
	}
	for _, part := range parts {
		if !validSegment(part) {
			return false
		}
	}
	return true
}

// validSegment excludes traversal, separators, control bytes and ambiguous names.
func validSegment(part string) bool {
	if len(part) == 0 || len(part) > maxSegment || !utf8.ValidString(part) || part == "." || part == ".." ||
		strings.ContainsAny(part, "\\:") || strings.HasSuffix(part, ".") || strings.HasSuffix(part, " ") {
		return false
	}
	for _, r := range part {
		if r < 32 || r == 127 {
			return false
		}
	}
	return true
}

// regularSize rejects special files and hard links before their contents are read.
func regularSize(f *os.File) (int64, error) {
	var st unix.Stat_t
	if err := unix.Fstat(int(f.Fd()), &st); err != nil {
		return 0, ErrIO
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG || st.Nlink != 1 || st.Size < 0 {
		return 0, ErrUnsafe
	}
	return st.Size, nil
}

// openRegular verifies an inode before reopening it without re-resolving its name.
func openRegular(dir *os.File, name string) (*os.File, error) {
	ref, err := openAt(dir, name, unix.O_PATH, 0)
	if err != nil {
		return nil, err
	}
	defer ref.Close()
	if _, err := regularSize(ref); err != nil {
		return nil, err
	}
	fd, err := unix.Open("/proc/self/fd/"+strconv.FormatUint(uint64(ref.Fd()), 10), unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, ErrUnsupported
	}
	f := os.NewFile(uintptr(fd), name)
	if _, err := regularSize(f); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// hashFile hashes a complete bounded regular file and checks its size.
func (s *Store) hashFile(f *os.File) (string, int64, error) {
	before, err := regularSize(f)
	if err != nil {
		return "", 0, err
	}
	if before > s.limits.FileBytes {
		return "", 0, ErrLimit
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return "", 0, ErrIO
	}
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, s.limits.FileBytes+1))
	if err != nil {
		return "", 0, ErrIO
	}
	if n > s.limits.FileBytes {
		return "", 0, ErrLimit
	}
	after, err := regularSize(f)
	if err != nil {
		return "", 0, err
	}
	if before != after || after != n {
		return "", 0, ErrConflict
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

// matchVersion verifies the target contents twice before a mutation.
func (s *Store) matchVersion(dir *os.File, name, version string) error {
	f, err := openRegular(dir, name)
	if err != nil {
		return err
	}
	defer f.Close()
	first, _, err := s.hashFile(f)
	if err != nil {
		return err
	}
	second, _, err := s.hashFile(f)
	if err != nil {
		return err
	}
	if first != version || second != first {
		return ErrConflict
	}
	return nil
}

// validVersion accepts only canonical content digests.
func validVersion(version string) bool {
	return len(version) == 64 && strings.Trim(version, "0123456789abcdef") == ""
}

// usage scans every root before a write, failing closed on incomplete scans.
func (s *Store) usage(wanted string) (int64, int64, error) {
	dir, err := openAt(s.dir, ".", unix.O_RDONLY|unix.O_DIRECTORY, 0)
	if err != nil {
		return 0, 0, err
	}
	defer dir.Close()
	count := 0
	var local, global int64
	for {
		names, err := dir.Readdirnames(128)
		if err != nil && err != io.EOF {
			return 0, 0, ErrIO
		}
		for _, name := range names {
			count++
			if count >= maxEntries {
				return 0, 0, ErrLimit
			}
			if len(name) != 32 || strings.Trim(name, "0123456789abcdef") != "" {
				return 0, 0, ErrUnsafe
			}
			root, e := openAt(dir, name, unix.O_RDONLY|unix.O_DIRECTORY, 0)
			if e != nil {
				return 0, 0, e
			}
			n, e := scan(root, 0, &count, s.limits.GlobalBytes)
			root.Close()
			if e != nil {
				return 0, 0, e
			}
			if n > s.limits.GlobalBytes-global {
				return 0, 0, ErrLimit
			}
			global += n
			if name == wanted {
				local = n
			}
		}
		if err == io.EOF {
			break
		}
	}
	if local > s.limits.RootBytes {
		return 0, 0, ErrLimit
	}
	return local, global, nil
}

// scan sums regular files without following links and limits work and depth.
func scan(dir *os.File, depth int, count *int, ceiling int64) (int64, error) {
	var total int64
	for {
		names, err := dir.Readdirnames(128)
		if err != nil && err != io.EOF {
			return 0, ErrIO
		}
		for _, name := range names {
			*count++
			if *count >= maxEntries {
				return 0, ErrLimit
			}
			if !validSegment(name) || depth >= maxDepth {
				return 0, ErrUnsafe
			}
			var st unix.Stat_t
			if err := unix.Fstatat(int(dir.Fd()), name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
				return 0, mapError(err)
			}
			var size int64
			switch st.Mode & unix.S_IFMT {
			case unix.S_IFDIR:
				child, err := openAt(dir, name, unix.O_RDONLY|unix.O_DIRECTORY, 0)
				if err != nil {
					return 0, err
				}
				size, err = scan(child, depth+1, count, ceiling)
				child.Close()
				if err != nil {
					return 0, err
				}
			case unix.S_IFREG:
				if st.Nlink != 1 || st.Size < 0 {
					return 0, ErrUnsafe
				}
				size = st.Size
			default:
				return 0, ErrUnsafe
			}
			if size > ceiling-total {
				return 0, ErrLimit
			}
			total += size
		}
		if err == io.EOF {
			return total, nil
		}
	}
}

// mapError converts filesystem errors into messages that never contain paths.
func mapError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, unix.ENOSYS), errors.Is(err, unix.EINVAL), errors.Is(err, unix.EOPNOTSUPP):
		return ErrUnsupported
	case errors.Is(err, unix.ELOOP), errors.Is(err, unix.EXDEV):
		return ErrUnsafe
	case errors.Is(err, fs.ErrNotExist), errors.Is(err, unix.ENOTDIR):
		return ErrNotFound
	case errors.Is(err, fs.ErrExist):
		return ErrExists
	default:
		return ErrIO
	}
}
