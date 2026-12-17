// This file reads plain text, Markdown and CSV. They need no parsing: the
// bytes are checked to be real text and kept as they are.
package docconv

import (
	"bytes"
	"unicode/utf16"
	"unicode/utf8"
)

// decodeText returns the UTF-8 text of data, handling a UTF-8 or UTF-16 byte
// order mark. ok is false when the bytes are not text.
func decodeText(data []byte) (string, bool) {
	switch {
	case bytes.HasPrefix(data, []byte{0xFF, 0xFE}), bytes.HasPrefix(data, []byte{0xFE, 0xFF}):
		le := data[0] == 0xFF
		body := data[2:]
		units := make([]uint16, len(body)/2)
		for i := range units {
			if le {
				units[i] = uint16(body[2*i]) | uint16(body[2*i+1])<<8
			} else {
				units[i] = uint16(body[2*i])<<8 | uint16(body[2*i+1])
			}
		}
		return string(utf16.Decode(units)), true
	case bytes.HasPrefix(data, []byte{0xEF, 0xBB, 0xBF}):
		data = data[3:]
	}
	if !utf8.Valid(data) {
		return "", false
	}
	return string(data), true
}

// looksLikeText reports whether data is text: valid UTF-8 (or UTF-16 with a
// byte order mark) with no NUL bytes and almost no control characters.
func looksLikeText(data []byte) bool {
	text, ok := decodeText(data)
	if !ok || len(text) == 0 {
		return false
	}
	control := 0
	for _, r := range text {
		if r == 0 {
			return false
		}
		if r < 0x20 && r != '\n' && r != '\r' && r != '\t' && r != '\f' {
			control++
		}
	}
	return control*100 <= len(text)
}

// convertText keeps text as it is, cut at the text cap.
func convertText(data []byte) (Result, error) {
	text, ok := decodeText(data)
	if !ok {
		return Result{}, ErrUnsupported
	}
	s := &sink{limit: MaxTextBytes}
	_ = s.write(text)
	return Result{Text: s.b.String(), Truncated: s.truncated}, nil
}
