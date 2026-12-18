// Package fileaccess resolves source-qualified file references to stored bytes.
// It never accepts filesystem paths or substitutes transformed attachments.
package fileaccess

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"unicode"

	"falco/internal/artifacts"
	"falco/internal/attachments"
	"falco/internal/docconv"
	"falco/internal/library"
)

// Ref identifies one file in exactly one source.
type Ref struct {
	Source string `json:"source"`
	ID     string `json:"id"`
}

// File contains the original bytes and their metadata.
type File struct {
	Name, MIME string
	Data       []byte
	SHA256     string
}

// Errors distinguish invalid references, absent records and missing originals.
var (
	ErrInvalid     = errors.New("invalid file reference")
	ErrNotFound    = errors.New("file not found")
	ErrUnavailable = errors.New("original file unavailable")
)

// Resolver reads the three independent file sources.
type Resolver struct {
	lib         *library.Store
	attachments *attachments.Store
	artifacts   *artifacts.Store
}

// New creates a resolver over the supplied stores.
func New(lib *library.Store, attachments *attachments.Store, artifacts *artifacts.Store) *Resolver {
	return &Resolver{lib: lib, attachments: attachments, artifacts: artifacts}
}

// Resolve reads only the named source and computes the hash of the returned bytes.
func (r *Resolver) Resolve(ctx context.Context, ref Ref) (File, error) {
	if !attachments.ValidID(ref.ID) {
		return File{}, ErrInvalid
	}
	var f File
	switch ref.Source {
	case "library":
		if r == nil || r.lib == nil {
			return f, ErrUnavailable
		}
		meta, data, err := r.lib.Original(ctx, ref.ID)
		if errors.Is(err, library.ErrNotFound) {
			return f, ErrNotFound
		}
		if err != nil {
			return f, err
		}
		format, err := docconv.Detect(data)
		if err != nil || string(format) != meta.Format {
			return f, ErrUnavailable
		}
		f.Name, f.MIME, f.Data = meta.Name, libraryMIME[meta.Format], data
	case "attachment":
		if r == nil || r.attachments == nil {
			return f, ErrUnavailable
		}
		meta, data, err := r.attachments.Original(ctx, ref.ID)
		if errors.Is(err, attachments.ErrNotFound) {
			return f, ErrNotFound
		}
		if errors.Is(err, attachments.ErrUnavailable) {
			return f, ErrUnavailable
		}
		if err != nil {
			return f, err
		}
		if meta.Kind == attachments.Image {
			mimeType, kind, err := artifacts.Sniff(data)
			if err != nil || kind != artifacts.Image || mimeType != meta.MIME {
				return f, ErrUnavailable
			}
		} else if meta.Kind != attachments.PDF || meta.MIME != "application/pdf" ||
			!bytes.Contains(data[:min(len(data), 1024)], []byte("%PDF-")) {
			return f, ErrUnavailable
		}
		f.Name, f.MIME, f.Data = meta.Name, meta.MIME, data
	case "artifact":
		if r == nil || r.artifacts == nil {
			return f, ErrUnavailable
		}
		meta, data, err := r.artifacts.Get(ctx, ref.ID)
		if errors.Is(err, artifacts.ErrNotFound) {
			return f, ErrNotFound
		}
		if err != nil {
			return f, err
		}
		typ, kind, err := artifacts.Sniff(data)
		if err != nil || typ != meta.MIME || kind != meta.Kind {
			return f, ErrUnavailable
		}
		ext := map[string]string{"image/png": "png", "image/jpeg": "jpg", "image/gif": "gif", "image/webp": "webp", "audio/mpeg": "mp3", "audio/wav": "wav", "audio/ogg": "ogg", "audio/flac": "flac", "audio/aac": "aac", "audio/mp4": "m4a"}[typ]
		if ext == "" {
			return f, ErrUnavailable
		}
		f.Name, f.MIME, f.Data = "artifact-"+ref.ID+"."+ext, typ, data
	default:
		return f, ErrInvalid
	}
	f.Name = library.CleanName(strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, f.Name))
	if f.Name == "" || f.MIME == "" || len(f.Data) == 0 || strings.ContainsAny(f.MIME, "\r\n") {
		return File{}, ErrUnavailable
	}
	sum := sha256.Sum256(f.Data)
	f.SHA256 = hex.EncodeToString(sum[:])
	return f, nil
}

// libraryMIME maps verified document formats to MIME types for sending.
var libraryMIME = map[string]string{
	"pdf": "application/pdf", "text": "text/plain",
	"docx": "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
	"xlsx": "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
	"pptx": "application/vnd.openxmlformats-officedocument.presentationml.presentation",
	"odt":  "application/vnd.oasis.opendocument.text",
	"ods":  "application/vnd.oasis.opendocument.spreadsheet",
	"odp":  "application/vnd.oasis.opendocument.presentation",
}
