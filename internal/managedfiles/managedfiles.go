// Package managedfiles stores bounded files under private, managed local roots.
package managedfiles

import "errors"

var (
	ErrInvalid     = errors.New("invalid managed file name or limit")
	ErrNotFound    = errors.New("managed file not found")
	ErrExists      = errors.New("managed file already exists")
	ErrLimit       = errors.New("managed file limit exceeded")
	ErrUnsafe      = errors.New("unsafe managed file entry")
	ErrInUse       = errors.New("managed file store already open")
	ErrConflict    = errors.New("managed file version conflict")
	ErrIO          = errors.New("managed file I/O failure")
	ErrUnsupported = errors.New("secure managed file operations unsupported")
)

// Limits bounds each file, each root, and all roots in one manager.
type Limits struct {
	FileBytes   int64
	RootBytes   int64
	GlobalBytes int64
}

// Entry describes one regular file or directory, without exposing a host path.
type Entry struct {
	Name  string
	IsDir bool
	Size  int64
}

// Page holds a bounded byte range and its content-derived version.
type Page struct {
	Data       []byte
	Version    string
	NextOffset int64
	EOF        bool
}

// MaxCleanupEntries bounds the number of entries removed in one cleanup call.
const MaxCleanupEntries = 100
