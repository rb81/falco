//go:build !linux

// This file refuses passphrase file operations on platforms without the Linux
// protections, failing closed like the secrets package does for its keys.
package backup

import "errors"

// ErrUnsupportedPlatform means the platform lacks the strict file checks the
// passphrase file requires.
var ErrUnsupportedPlatform = errors.New("backup: unsupported platform")

// writePassphraseFile refuses to write a passphrase without the Linux protections.
func writePassphraseFile(string, string) error {
	return ErrUnsupportedPlatform
}

// readPassphraseFile refuses to read a passphrase without the Linux protections.
func readPassphraseFile(string) (string, error) {
	return "", ErrUnsupportedPlatform
}

// removePassphraseFile refuses to remove a passphrase without the Linux protections.
func removePassphraseFile(string) error {
	return ErrUnsupportedPlatform
}
