//go:build linux

// This file identifies cross-device rename failures on Linux, the case
// movePath falls back to copy-then-delete for (a data directory on its own
// filesystem, such as a mounted volume).
package backup

import (
	"errors"
	"syscall"
)

// isCrossDevice reports whether err is a rename across filesystems.
func isCrossDevice(err error) bool { return errors.Is(err, syscall.EXDEV) }
