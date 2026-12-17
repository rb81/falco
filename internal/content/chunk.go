// This file cuts text into chunks. Chunks are the unit of storage, keyword
// search, reading and embedding, so the cutting rules are in one place. Chunks
// do not overlap: joining them in order gives back the exact original text,
// which keeps "read the whole item" simple and the stored size small.
package content

import (
	"strings"
	"unicode/utf8"
)

// Split cuts text into pieces of at most size bytes. It prefers to cut after a
// blank line, then after a line end, then after a sentence end, then at a
// space, and only cuts in the middle of a word when there is no other choice.
// It never splits a UTF-8 character. Only the second half of a piece is
// searched for a boundary, so pieces are never tiny.
func Split(text string, size int) []string {
	var chunks []string
	for len(text) > size {
		end := size
		for end > 0 && !utf8.RuneStart(text[end]) {
			end--
		}
		if cut := boundary(text[:end]); cut > 0 {
			end = cut
		}
		chunks = append(chunks, text[:end])
		text = text[end:]
	}
	if len(text) > 0 {
		chunks = append(chunks, text)
	}
	return chunks
}

// boundary returns the best cut position inside head, or 0 when it has no
// boundary in its second half.
func boundary(head string) int {
	floor := len(head) / 2
	for _, sep := range []string{"\n\n", "\n", ". ", "? ", "! ", " "} {
		if i := strings.LastIndex(head, sep); i >= floor {
			return i + len(sep)
		}
	}
	return 0
}
