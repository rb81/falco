// This file holds the Library's media support: images, audio and video can be
// kept as Library files. Media has no
// text to extract, so a media file is stored ready at once, is never queued
// for conversion, and is not searchable — it is kept for its bytes, which can
// be viewed or downloaded like any other original. Nothing is preserved
// automatically: media enters the Library only when the agent saves it with
// the save_artifact tool or the user saves it from the chat view or the
// Library page. See docs/library.md.
package library

import (
	"net/http"
	"strings"

	"falco/internal/artifacts"
)

// MediaFormat returns the format name to store for media bytes (the sniffed
// MIME type, such as "image/png"), or "" when the bytes are not allowed media.
// The type is decided by the bytes, never by the name.
func MediaFormat(data []byte) string {
	if mime, _, err := artifacts.Sniff(data); err == nil {
		return mime
	}
	// Video is supported by the Library, not the generated artifact pipeline.
	switch mime := http.DetectContentType(data); mime {
	case "video/mp4", "video/webm":
		return mime
	default:
		return ""
	}
}

// IsMedia reports whether a stored format name is a media MIME type, as
// opposed to a document format the converter reports.
func IsMedia(format string) bool {
	return strings.HasPrefix(format, "image/") || strings.HasPrefix(format, "audio/") || strings.HasPrefix(format, "video/")
}
