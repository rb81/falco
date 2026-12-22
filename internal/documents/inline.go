// This file parses inline Markdown spans — **bold**, *italic*, ***bold
// italic***, `code` and the underscore forms __bold__ and _italic_ — into
// styled runs shared by the PDF, DOCX and PPTX generators. Spans do not nest;
// unmatched markers are kept as literal text, so nothing is dropped.
package documents

import "strings"

// span is one run of text with inline styling.
type span struct {
	text   string
	bold   bool
	italic bool
	code   bool
}

// markerStyle describes what a marker pair means.
type markerStyle struct {
	bold   bool
	italic bool
	code   bool
}

// parseInline splits text into styled spans. The longest marker wins at each
// position; a marker without a closing partner is emitted literally.
func parseInline(text string) []span {
	var spans []span
	var plain strings.Builder
	flush := func() {
		if plain.Len() > 0 {
			spans = append(spans, span{text: plain.String()})
			plain.Reset()
		}
	}
	i := 0
	for i < len(text) {
		marker, style := matchMarker(text[i:])
		if marker == "" {
			plain.WriteByte(text[i])
			i++
			continue
		}
		rest := text[i+len(marker):]
		end := strings.Index(rest, marker)
		if end <= 0 {
			// No closing marker (or an empty span): keep the marker literal.
			plain.WriteString(marker)
			i += len(marker)
			continue
		}
		flush()
		spans = append(spans, span{
			text:   rest[:end],
			bold:   style.bold,
			italic: style.italic,
			code:   style.code,
		})
		i += len(marker) + end + len(marker)
	}
	flush()
	return spans
}

// matchMarker returns the marker at the start of s and what it means.
func matchMarker(s string) (string, markerStyle) {
	switch {
	case strings.HasPrefix(s, "***"), strings.HasPrefix(s, "___"):
		return s[:3], markerStyle{bold: true, italic: true}
	case strings.HasPrefix(s, "**"), strings.HasPrefix(s, "__"):
		return s[:2], markerStyle{bold: true}
	case strings.HasPrefix(s, "`"):
		return "`", markerStyle{code: true}
	case strings.HasPrefix(s, "*"):
		return "*", markerStyle{italic: true}
	case strings.HasPrefix(s, "_"):
		return "_", markerStyle{italic: true}
	}
	return "", markerStyle{}
}

// plainSpan wraps text as a single unstyled span.
func plainSpan(text string) []span {
	return []span{{text: text}}
}
