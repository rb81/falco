// This file parses the spoken block of a voice-mode reply. In voice mode the
// model starts its text with <spoken>...</spoken>: a short reply meant to be
// read aloud. The block is a small tagged prefix because it can be recognised
// while the text is still streaming, needs no JSON escaping and costs few
// tokens. Parsing is a pure function of the text so far, so it can be run on
// every streamed snapshot and always gives the same answer for the same text.
package voice

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// Tags that mark the spoken block, and the limit on its size. A block longer
// than MaxSpeechBytes is treated as ordinary text, because a model that
// writes a long "spoken" part has not followed the instruction and reading
// it all aloud would not be a short reply.
const (
	OpenTag        = "<spoken>"
	CloseTag       = "</spoken>"
	MaxSpeechBytes = 1024
)

// Parsed is what one parse of the reply so far found.
type Parsed struct {
	// Speech is the cleaned text to read aloud; empty unless HasSpeech.
	Speech string
	// HasSpeech is true once a complete, valid block was found at the start.
	HasSpeech bool
	// Body is the reply to show and store, without any markers.
	Body string
	// Pending is true while the start of the reply may still turn out to be
	// the spoken block; Body is empty then so half a tag is never shown.
	Pending bool
}

// Parse reads the model's text so far. final says the reply is complete, so
// an unfinished block can no longer be finished. Only a block at the very
// start counts; any other tag is removed from the body. A missing, empty,
// oversized or unterminated block gives no speech and keeps its text visible.
func Parse(raw string, final bool) Parsed {
	text := strings.TrimLeftFunc(raw, unicode.IsSpace)
	if !strings.HasPrefix(text, OpenTag) {
		if !final && len(text) > 0 && strings.HasPrefix(OpenTag, text) {
			return Parsed{Pending: true}
		}
		return Parsed{Body: cleanBody(raw, final)}
	}
	rest := text[len(OpenTag):]
	end := strings.Index(rest, CloseTag)
	if end < 0 {
		if !final && len(rest) <= MaxSpeechBytes {
			return Parsed{Pending: true}
		}
		return Parsed{Body: cleanBody(rest, final)}
	}
	inner, after := rest[:end], rest[end+len(CloseTag):]
	speech := CleanSpeech(inner)
	if len(inner) > MaxSpeechBytes || speech == "" {
		return Parsed{Body: cleanBody(inner+after, final)}
	}
	body := cleanBody(after, final)
	if body == "" && final {
		// A reply that is only the spoken part is also the written answer.
		body = speech
	}
	return Parsed{Speech: speech, HasSpeech: true, Body: body}
}

// CleanSpeech makes text safe to hand to a speech model: valid UTF-8, no
// control characters, no tag characters and single spaces only.
func CleanSpeech(s string) string {
	s = strings.ToValidUTF8(s, "")
	s = strings.Map(func(r rune) rune {
		switch {
		case r == '<' || r == '>':
			return ' '
		case unicode.IsSpace(r):
			return ' '
		case unicode.IsControl(r):
			return -1
		}
		return r
	}, s)
	return strings.Join(strings.Fields(s), " ")
}

// cleanBody removes complete duplicate blocks and stray tags from reply text
// and trims the start. While streaming it also hides a trailing partial tag.
func cleanBody(s string, final bool) string {
	for {
		start := strings.Index(s, OpenTag)
		if start < 0 {
			break
		}
		end := strings.Index(s[start:], CloseTag)
		if end < 0 {
			break
		}
		s = s[:start] + s[start+end+len(CloseTag):]
	}
	s = strings.ReplaceAll(strings.ReplaceAll(s, OpenTag, ""), CloseTag, "")
	if !final {
		s = hidePartialTag(s)
	}
	return strings.TrimLeftFunc(s, unicode.IsSpace)
}

// hidePartialTag cuts a trailing "<", "<sp", "</spok" and so on, which may
// become a tag with the next chunk of text.
func hidePartialTag(s string) string {
	i := strings.LastIndexByte(s, '<')
	if i < 0 || len(s)-i >= len(CloseTag) {
		return s
	}
	tail := s[i:]
	if strings.HasPrefix(OpenTag, tail) || strings.HasPrefix(CloseTag, tail) {
		return s[:i]
	}
	return s
}

// Tracker makes sure one reply produces at most one speech event, however
// many streamed snapshots are parsed.
type Tracker struct{ done bool }

// Observe parses the text so far and returns the speech to emit the first
// time a valid block is complete, and nothing afterwards.
func (t *Tracker) Observe(raw string, final bool) (Parsed, string) {
	p := Parse(raw, final)
	if p.HasSpeech && !t.done {
		t.done = true
		return p, p.Speech
	}
	return p, ""
}

// Emitted says whether a speech event was already produced for this reply.
func (t *Tracker) Emitted() bool { return t.done }

// Truncate shortens s to at most n bytes on a rune boundary.
func Truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
