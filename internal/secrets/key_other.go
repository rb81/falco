//go:build !linux

// This file rejects key operations on platforms without secure key handling.
package secrets

// checkPlatform fails closed where the key implementation is unavailable.
func checkPlatform() error {
	return ErrUnsupportedPlatform
}

// createKey refuses to create a key without the Linux protections.
func createKey(string) ([]byte, error) {
	return nil, ErrUnsupportedPlatform
}

// readKey refuses to read a key without the Linux protections.
func readKey(string) ([]byte, error) {
	return nil, ErrUnsupportedPlatform
}

// ReadKeyFile refuses to read a key without the Linux protections.
func ReadKeyFile(string) ([]byte, error) {
	return nil, ErrUnsupportedPlatform
}
