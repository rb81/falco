//go:build !linux

// Other platforms fail closed until they have an equivalent confinement backend.
package managedfiles

// Store is unavailable on this platform.
type Store struct{}

// Open refuses to create a store without a confinement backend.
func Open(string, Limits) (*Store, error) { return nil, ErrUnsupported }

// Close reports that this platform is unsupported.
func (*Store) Close() error { return ErrUnsupported }

// CreateRoot reports that this platform is unsupported.
func (*Store) CreateRoot() (string, error) { return "", ErrUnsupported }

// Mkdir reports that this platform is unsupported.
func (*Store) Mkdir(string, string) error { return ErrUnsupported }

// CreateFile reports that this platform is unsupported.
func (*Store) CreateFile(string, string, []byte) error { return ErrUnsupported }

// ReplaceFile reports that this platform is unsupported.
func (*Store) ReplaceFile(string, string, []byte, string) error { return ErrUnsupported }

// ReadFile reports that this platform is unsupported.
func (*Store) ReadFile(string, string) ([]byte, error) { return nil, ErrUnsupported }

// FileVersion reports that this platform is unsupported.
func (*Store) FileVersion(string, string) (string, int64, error) { return "", 0, ErrUnsupported }

// ReadPage reports that this platform is unsupported.
func (*Store) ReadPage(string, string, int64, int, string) (Page, error) {
	return Page{}, ErrUnsupported
}

// MoveFile reports that this platform is unsupported.
func (*Store) MoveFile(string, string, string, string) error { return ErrUnsupported }

// DeleteFile reports that this platform is unsupported.
func (*Store) DeleteFile(string, string, string) error { return ErrUnsupported }

// RemoveDir reports that this platform is unsupported.
func (*Store) RemoveDir(string, string) error { return ErrUnsupported }

// CleanupRoot reports that this platform is unsupported.
func (*Store) CleanupRoot(string, int) (int, bool, error) { return 0, false, ErrUnsupported }

// RemoveRoot reports that this platform is unsupported.
func (*Store) RemoveRoot(string) error { return ErrUnsupported }

// List reports that this platform is unsupported.
func (*Store) List(string, string, int) ([]Entry, bool, error) {
	return nil, false, ErrUnsupported
}

// ListPage reports that this platform is unsupported.
func (*Store) ListPage(string, string, string, int) ([]Entry, bool, error) {
	return nil, false, ErrUnsupported
}
