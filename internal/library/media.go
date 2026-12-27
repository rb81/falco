// This file holds the Library's media support: images and audio (the formats
// the artifact allow-list accepts) can be kept as Library files. Media has no
// text to extract, so a media file is stored ready at once, is never queued
// for conversion, and is not searchable — it is kept for its bytes, which can
// be viewed or downloaded like any other original. Nothing is preserved
// automatically: media enters the Library only when the agent saves it with
// the save_artifact tool or the user saves it from the chat view or the
// Library page. See docs/library.md.
package library

import (
	"strings"

	"falco/internal/artifacts"
)

// mediaFormat returns the format name to store for media bytes (the sniffed
// MIME type, such as "image/png"), or "" when the bytes are not allowed media.
// The type is decided by the bytes, never by the name.
func mediaFormat(data []byte) string {
	mime, _, err := artifacts.Sniff(data)
	if err != nil {
		return ""
	}
	return mime
}

// IsMedia reports whether a stored format name is a media format (an image or
// audio MIME type), as opposed to a document format the converter reports.
func IsMedia(format string) bool {
	return strings.HasPrefix(format, "image/") || strings.HasPrefix(format, "audio/")
}
