//go:build !linux

// This file stubs the cross-device check off-Linux: without the EXDEV errno
// the fallback cannot distinguish a cross-device rename, so the error
// propagates instead of copying.
package backup

// isCrossDevice always reports false off-Linux.
func isCrossDevice(error) bool { return false }
