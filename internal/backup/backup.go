// Package backup creates, verifies and restores encrypted backups of a Falco
// data directory: a consistent snapshot of the database together with the
// secrets master key, sealed in one passphrase-encrypted archive (format and
// flow: docs/backup.md). Archives are written atomically into a backups
// directory, listed for the settings page, and purged under a retention count
// only after a newer archive has verified. Restore materializes an archive
// into a staging directory; swapping it in is the caller's job. The package
// names no plugin or vendor.
package backup

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"falco/internal/secrets"
)

// Errors the package returns; tests and callers match them with errors.Is.
var (
	// ErrWrongPassphrase means the archive did not authenticate with the given passphrase.
	ErrWrongPassphrase = errors.New("backup: wrong passphrase")
	// ErrUnsupportedVersion means the archive header names a format this build does not read.
	ErrUnsupportedVersion = errors.New("backup: unsupported archive version")
	// ErrInvalidArchive means the archive is malformed, truncated or fails authentication.
	ErrInvalidArchive = errors.New("backup: invalid archive")
	// ErrShortPassphrase means the passphrase is shorter than MinPassphraseLen.
	ErrShortPassphrase = errors.New("backup: passphrase too short")
	// ErrInvalid means an argument is missing or out of range.
	ErrInvalid = errors.New("backup: invalid argument")
)

const (
	// FormatVersion is the archive format this package writes and reads.
	FormatVersion = 1
	// MinPassphraseLen is the shortest passphrase an archive accepts.
	MinPassphraseLen = 12
	// maxPassphraseLen bounds the passphrase so key derivation stays cheap.
	maxPassphraseLen = 1024
	// Extension is the file name extension of an archive.
	Extension = ".falco-backup"
	// masterKeyLen is the size of the secrets master key (secrets.keySize).
	masterKeyLen = 32
)

// Options tweaks archive writing. The zero value uses the defaults; tests use
// small key-derivation parameters to stay fast. Readers take the parameters
// from the archive header, so Options never applies to Open, Extract or Verify.
type Options struct {
	// ArgonTime is the Argon2id iteration count (default 3).
	ArgonTime uint32
	// ArgonMemory is the Argon2id memory in KiB (default 65536, that is 64 MiB).
	ArgonMemory uint32
	// ArgonThreads is the Argon2id parallelism (default 4).
	ArgonThreads uint8
}

// params returns the key-derivation parameters, filling defaults for zero fields.
func (o Options) params() (time uint32, memory uint32, threads uint8) {
	t, m, th := o.ArgonTime, o.ArgonMemory, o.ArgonThreads
	if t == 0 {
		t = 3
	}
	if m == 0 {
		m = 64 * 1024
	}
	if th == 0 {
		th = 4
	}
	return t, m, th
}

// checkPassphrase enforces the passphrase policy on every write path.
func checkPassphrase(p string) error {
	n := len([]rune(p))
	if n < MinPassphraseLen {
		return fmt.Errorf("%w: use at least %d characters", ErrShortPassphrase, MinPassphraseLen)
	}
	if n > maxPassphraseLen {
		return fmt.Errorf("%w: passphrase is too long", ErrInvalid)
	}
	return nil
}

// Info describes one archive file in a backups directory.
type Info struct {
	Name    string
	Size    int64
	ModTime time.Time
	// Created is the backup time parsed from the file name (UTC).
	Created time.Time
	// OneTime marks a manually created archive, which expires instead of
	// counting against the scheduled retention count.
	OneTime bool
}

// Name returns the archive file name for a backup taken at t. The name carries
// the kind and the UTC time so List, Purge and SweepOneTime need no side data.
func Name(t time.Time, oneTime bool) string {
	kind := "scheduled"
	if oneTime {
		kind = "once"
	}
	return fmt.Sprintf("falco-backup-%s-%s%s", kind, t.UTC().Format("20060102-150405"), Extension)
}

// ParseName extracts the backup time and kind from an archive file name,
// tolerating the "-2", "-3" ... suffixes freeName adds on a same-second collision.
func ParseName(name string) (at time.Time, oneTime bool, ok bool) {
	if !strings.HasSuffix(name, Extension) {
		return time.Time{}, false, false
	}
	parts := strings.Split(strings.TrimSuffix(name, Extension), "-")
	if len(parts) != 5 && len(parts) != 6 {
		return time.Time{}, false, false
	}
	if parts[0] != "falco" || parts[1] != "backup" {
		return time.Time{}, false, false
	}
	switch parts[2] {
	case "scheduled":
	case "once":
		oneTime = true
	default:
		return time.Time{}, false, false
	}
	if len(parts) == 6 {
		if _, err := strconv.Atoi(parts[5]); err != nil {
			return time.Time{}, false, false
		}
	}
	at, err := time.Parse("20060102-150405", parts[3]+"-"+parts[4])
	if err != nil {
		return time.Time{}, false, false
	}
	return at, oneTime, true
}

// freeName picks an unused archive name in dir for a backup at t, adding a
// numeric suffix when several backups fall in the same second.
func freeName(dir string, t time.Time, oneTime bool) (name, final string, err error) {
	base := Name(t, oneTime)
	for i := 1; i <= 100; i++ {
		name = base
		if i > 1 {
			name = strings.TrimSuffix(base, Extension) + "-" + strconv.Itoa(i) + Extension
		}
		final = filepath.Join(dir, name)
		if _, statErr := os.Stat(final); errors.Is(statErr, os.ErrNotExist) {
			return name, final, nil
		}
	}
	return "", "", fmt.Errorf("%w: no free archive name in %s", ErrInvalid, dir)
}

// Create snapshots the live database and writes a new encrypted archive into
// dir, returning the archive's file name. The write is atomic (temp file,
// sync, rename), so a partial archive never appears under its final name, and
// the archive file is owner-only (0600). The snapshot is consistent while the
// app keeps running; the master key is read through secrets.ReadKeyFile, so a
// key file that fails the strict checks fails the backup.
func Create(ctx context.Context, db *sql.DB, dataDir, dir, passphrase string, oneTime bool, o Options) (string, error) {
	if err := checkPassphrase(passphrase); err != nil {
		return "", err
	}
	if db == nil || dataDir == "" || dir == "" {
		return "", fmt.Errorf("%w: database, data directory and backups directory are required", ErrInvalid)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("backup: create backups directory: %w", err)
	}
	// VACUUM INTO refuses an existing destination, so the temp name is reserved
	// and released before the snapshot runs.
	snap, err := os.CreateTemp(dir, ".snapshot-*")
	if err != nil {
		return "", fmt.Errorf("backup: reserve snapshot path: %w", err)
	}
	snapPath := snap.Name()
	_ = snap.Close()
	_ = os.Remove(snapPath)
	defer os.Remove(snapPath)
	if err := Snapshot(ctx, db, snapPath); err != nil {
		return "", err
	}
	key, err := secrets.ReadKeyFile(filepath.Join(dataDir, "keys", "master.key"))
	if err != nil {
		return "", fmt.Errorf("backup: read master key: %w", err)
	}
	name, final, err := freeName(dir, time.Now(), oneTime)
	if err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp(dir, ".archive-*")
	if err != nil {
		return "", fmt.Errorf("backup: create temp archive: %w", err)
	}
	tmpPath := tmp.Name()
	defer func() {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
	}()
	entries := []archiveEntry{
		{
			name:    dbEntryName,
			size:    fileSize(snapPath),
			modTime: time.Now().UTC(),
			open:    func() (io.ReadCloser, error) { return os.Open(snapPath) },
		},
		{
			name:    keyEntryName,
			size:    int64(len(key)),
			modTime: time.Now().UTC(),
			open:    func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(key)), nil },
		},
	}
	if err := writeArchive(tmp, passphrase, entries, o); err != nil {
		return "", err
	}
	if err := tmp.Sync(); err != nil {
		return "", fmt.Errorf("backup: sync archive: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return "", fmt.Errorf("backup: close archive: %w", err)
	}
	if err := os.Rename(tmpPath, final); err != nil {
		return "", fmt.Errorf("backup: commit archive: %w", err)
	}
	if err := syncDir(dir); err != nil {
		return "", fmt.Errorf("backup: sync backups directory: %w", err)
	}
	return name, nil
}

// fileSize returns the size of the file at path, or -1 when it cannot be stated.
func fileSize(path string) int64 {
	st, err := os.Stat(path)
	if err != nil {
		return -1
	}
	return st.Size()
}

// syncDir flushes a directory so a rename inside it survives a crash.
func syncDir(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

// List returns the archives in dir, newest first. A missing directory is an
// empty list, not an error. Files whose names do not parse are ignored.
func List(dir string) ([]Info, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return []Info{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("backup: list: %w", err)
	}
	out := []Info{}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		at, oneTime, ok := ParseName(e.Name())
		if !ok {
			continue
		}
		st, err := e.Info()
		if err != nil {
			return nil, fmt.Errorf("backup: stat %s: %w", e.Name(), err)
		}
		out = append(out, Info{Name: e.Name(), Size: st.Size(), ModTime: st.ModTime(), Created: at, OneTime: oneTime})
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].Created.Equal(out[j].Created) {
			return out[i].Created.After(out[j].Created)
		}
		return out[i].Name > out[j].Name
	})
	return out, nil
}

// Purge removes the oldest scheduled archives in dir beyond the keep newest
// and returns the removed names. One-time archives are left to SweepOneTime.
// The caller must verify a newer archive before calling Purge, so a bad new
// backup never costs an older good one; Purge itself never removes the newest
// scheduled archive and refuses keep < 1.
func Purge(dir string, keep int) ([]string, error) {
	if keep < 1 {
		return nil, fmt.Errorf("%w: keep must be at least 1", ErrInvalid)
	}
	infos, err := List(dir)
	if err != nil {
		return nil, err
	}
	scheduled := []Info{}
	for _, in := range infos {
		if !in.OneTime {
			scheduled = append(scheduled, in)
		}
	}
	if len(scheduled) <= keep {
		return nil, nil
	}
	removed := []string{}
	for _, in := range scheduled[keep:] {
		if err := os.Remove(filepath.Join(dir, in.Name)); err != nil {
			return removed, fmt.Errorf("backup: purge %s: %w", in.Name, err)
		}
		removed = append(removed, in.Name)
	}
	return removed, nil
}

// SweepOneTime removes one-time archives older than maxAge, measured from the
// time in their name, and returns the removed names. Scheduled archives are
// never touched; their retention is Purge's job.
func SweepOneTime(dir string, now time.Time, maxAge time.Duration) ([]string, error) {
	if maxAge <= 0 {
		return nil, fmt.Errorf("%w: max age must be positive", ErrInvalid)
	}
	infos, err := List(dir)
	if err != nil {
		return nil, err
	}
	removed := []string{}
	for _, in := range infos {
		if !in.OneTime || now.Sub(in.Created) <= maxAge {
			continue
		}
		if err := os.Remove(filepath.Join(dir, in.Name)); err != nil {
			return removed, fmt.Errorf("backup: sweep %s: %w", in.Name, err)
		}
		removed = append(removed, in.Name)
	}
	return removed, nil
}
