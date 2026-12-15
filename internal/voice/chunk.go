// This file is the core's safe default for preparing text to be spoken: it
// strips markup the ear cannot use and splits the result into sentence-sized
// chunks. A voice plugin may do the same in its own "prepare" operation (so
// the rules can fit its model); this default is used only when a plugin
// declares none or its operation fails. Chunks are synthesised one by one, so
// the first sound starts after the first sentence rather than after the whole
// reply.
package voice

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Limits for prepared speech. Whatever a plugin returns is held to them too.
const (
	MaxChunkRunes = 220
	MaxChunks     = 12
	// FallbackSentences is how many sentences are spoken when the model gave
	// no spoken block.
	FallbackSentences = 2
)

var (
	fencePattern  = regexp.MustCompile("(?s)```.*?(```|$)")
	imagePattern  = regexp.MustCompile(`!\[[^\]]*\]\([^)]*\)`)
	linkPattern   = regexp.MustCompile(`\[([^\]]*)\]\([^)]*\)`)
	urlPattern    = regexp.MustCompile(`(?i)\b(https?://|www\.)\S+`)
	htmlPattern   = regexp.MustCompile(`<[^>\n]{1,200}>`)
	markupPattern = regexp.MustCompile("[`*_~#|]+")
	bulletPattern = regexp.MustCompile(`(?m)^\s*([-+*>]|\d+[.)])\s+`)
	spacePattern  = regexp.MustCompile(`[ \t\f\v]+`)
)

// Speakable removes code blocks, links, URLs, tags and markdown from text and
// returns plain prose. Paragraph breaks are kept as newlines.
func Speakable(text string) string {
	s := strings.ToValidUTF8(text, "")
	s = fencePattern.ReplaceAllString(s, "\n")
	s = imagePattern.ReplaceAllString(s, "")
	s = linkPattern.ReplaceAllString(s, "$1")
	s = urlPattern.ReplaceAllString(s, "")
	s = htmlPattern.ReplaceAllString(s, " ")
	s = bulletPattern.ReplaceAllString(s, "")
	s = markupPattern.ReplaceAllString(s, " ")
	s = strings.Map(func(r rune) rune {
		if r == '\n' || !unicode.IsControl(r) {
			return r
		}
		return -1
	}, s)
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = strings.TrimSpace(spacePattern.ReplaceAllString(l, " "))
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

// Chunk splits prose into sentence chunks of at most maxRunes runes, at most
// MaxChunks of them. Sentences end at . ! ? … or a line break; a sentence
// longer than the limit is cut at the last space before it.
func Chunk(text string, maxRunes int) []string {
	if maxRunes <= 0 || maxRunes > MaxChunkRunes {
		maxRunes = MaxChunkRunes
	}
	var out []string
	for _, sentence := range sentences(text) {
		for utf8.RuneCountInString(sentence) > maxRunes {
			cut := cutPoint(sentence, maxRunes)
			out = append(out, strings.TrimSpace(sentence[:cut]))
			sentence = strings.TrimSpace(sentence[cut:])
		}
		if sentence != "" {
			out = append(out, sentence)
		}
		if len(out) >= MaxChunks {
			return out[:MaxChunks]
		}
	}
	return out
}

// sentences splits text after sentence-ending punctuation and at line breaks.
func sentences(text string) []string {
	var out []string
	var cur strings.Builder
	runes := []rune(text)
	flush := func() {
		if s := strings.TrimSpace(cur.String()); s != "" {
			out = append(out, s)
		}
		cur.Reset()
	}
	for i, r := range runes {
		if r == '\n' {
			flush()
			continue
		}
		cur.WriteRune(r)
		if (r == '.' || r == '!' || r == '?' || r == '…') &&
			(i+1 == len(runes) || unicode.IsSpace(runes[i+1])) {
			flush()
		}
	}
	flush()
	return out
}

// cutPoint returns the byte offset at which to cut s: after the last space
// within maxRunes runes, or at maxRunes runes when there is no space.
func cutPoint(s string, maxRunes int) int {
	count, lastSpace := 0, -1
	for i, r := range s {
		if count == maxRunes {
			if lastSpace > 0 {
				return lastSpace
			}
			return i
		}
		if r == ' ' {
			lastSpace = i
		}
		count++
	}
	return len(s)
}

// Fallback builds a short spoken reply from a written answer when the model
// gave no spoken block: the first FallbackSentences sentences of its prose.
func Fallback(body string) string {
	parts := Chunk(Speakable(body), MaxChunkRunes)
	if len(parts) > FallbackSentences {
		parts = parts[:FallbackSentences]
	}
	return strings.Join(parts, " ")
}
