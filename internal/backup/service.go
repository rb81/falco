// This file binds the backup operations to one data directory, so the web
// layer and the scheduled runner share one object instead of passing paths
// around.
package backup

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// OneTimeMaxAge is how long a one-time archive stays in the backups directory
// before SweepOneTime removes it.
const OneTimeMaxAge = 7 * 24 * time.Hour

// Service operates on the backups directory of one data directory.
type Service struct {
	db      *sql.DB
	dataDir string
	dir     string
	// Options are the archive-writing parameters; the zero value uses the
	// defaults. Tests lower the key-derivation cost here.
	Options Options
}

// New returns a Service for the data directory holding db.
func New(db *sql.DB, dataDir string) *Service {
	return &Service{db: db, dataDir: dataDir, dir: filepath.Join(dataDir, "backups")}
}

// Dir returns the backups directory.
func (s *Service) Dir() string { return s.dir }

// List returns the archives newest first.
func (s *Service) List() ([]Info, error) { return List(s.dir) }

// Create writes a new archive and returns its description.
func (s *Service) Create(ctx context.Context, oneTime bool, passphrase string) (Info, error) {
	name, err := Create(ctx, s.db, s.dataDir, s.dir, passphrase, oneTime, s.Options)
	if err != nil {
		return Info{}, err
	}
	at, ot, _ := ParseName(name)
	st, err := os.Stat(filepath.Join(s.dir, name))
	if err != nil {
		return Info{}, fmt.Errorf("backup: stat new archive: %w", err)
	}
	return Info{Name: name, Size: st.Size(), ModTime: st.ModTime(), Created: at, OneTime: ot}, nil
}

// Path resolves an archive name inside the backups directory. Names that do
// not parse are refused, so no path traversal is possible.
func (s *Service) Path(name string) (string, error) {
	if _, _, ok := ParseName(name); !ok {
		return "", fmt.Errorf("%w: bad archive name %q", ErrInvalid, name)
	}
	return filepath.Join(s.dir, name), nil
}

// Open opens and passphrase-checks one archive.
func (s *Service) Open(name, passphrase string) (*Archive, error) {
	path, err := s.Path(name)
	if err != nil {
		return nil, err
	}
	return Open(path, passphrase)
}

// Verify decrypts and integrity-checks one archive.
func (s *Service) Verify(name, passphrase string) error {
	path, err := s.Path(name)
	if err != nil {
		return err
	}
	return Verify(path, passphrase)
}

// Delete removes one archive.
func (s *Service) Delete(name string) error {
	path, err := s.Path(name)
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil {
		return fmt.Errorf("backup: delete %s: %w", name, err)
	}
	return nil
}
