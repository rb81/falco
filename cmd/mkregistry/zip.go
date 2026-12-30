// This file packs a plugin's files into a deterministic zip: sorted entries,
// a fixed timestamp and fixed permissions, so the same source always produces
// the same bytes and the recorded hash is stable across machines and CI runs.
package main

import (
	"archive/zip"
	"bytes"
	"sort"
	"time"
)

// zipEpoch is the fixed modification time every entry gets (the earliest date
// the zip format can store), which keeps builds reproducible.
var zipEpoch = time.Date(1980, 1, 1, 0, 0, 0, 0, time.UTC)

// buildZip packs files (by package name) into a deterministic zip archive.
func buildZip(files map[string][]byte) ([]byte, error) {
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for _, name := range names {
		h := &zip.FileHeader{Name: name, Method: zip.Deflate}
		h.Modified = zipEpoch
		h.SetMode(0o644)
		fw, err := w.CreateHeader(h)
		if err != nil {
			return nil, err
		}
		if _, err := fw.Write(files[name]); err != nil {
			return nil, err
		}
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
