// This file tests the spoken-block parser, the default chunker, the fixed
// instruction and the mode registry.
package voice

import (
	"fmt"
	"strings"
	"testing"
)

// TestParse covers whole replies: normal, missing, duplicate, oversized,
// unterminated, empty and spoken-only.
func TestParse(t *testing.T) {
	big := strings.Repeat("a", MaxSpeechBytes+1)
	tests := []struct {
		name, in, speech, body string
		has                    bool
	}{
		{"normal", "<spoken>Hi there.</spoken>\n\nFull answer.", "Hi there.", "Full answer.", true},
		{"leading space", "  \n<spoken>Hi.</spoken>Body", "Hi.", "Body", true},
		{"missing", "Just an answer.", "", "Just an answer.", false},
		{"duplicate block removed", "<spoken>One.</spoken>Body <spoken>Two.</spoken> end", "One.", "Body  end", true},
		{"stray close tag", "<spoken>One.</spoken>Body</spoken>", "One.", "Body", true},
		{"block not at start", "Hello <spoken>No.</spoken> there", "", "Hello  there", false},
		{"oversized stays visible", "<spoken>" + big + "</spoken>rest", "", big + "rest", false},
		{"unterminated final", "<spoken>half a thought", "", "half a thought", false},
		{"empty block", "<spoken>  </spoken>Body", "", "Body", false},
		{"spoken only", "<spoken>Done.</spoken>", "Done.", "Done.", true},
		{"markup in speech", "<spoken>Hi <b>there</b>\n friend.</spoken>x", "Hi b there /b friend.", "x", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := Parse(tt.in, true)
			if p.HasSpeech != tt.has || p.Speech != tt.speech || p.Body != tt.body || p.Pending {
				t.Fatalf("got %+v", p)
			}
		})
	}
}

// TestParseStreaming feeds a reply one character at a time: nothing of the
// markers may show, speech appears once, and the final result matches the
// whole-text result.
func TestParseStreaming(t *testing.T) {
	full := "<spoken>Sure, one moment.</spoken>Here is the long answer with <b>detail</b>."
	var tr Tracker
	emitted := 0
	for i := 1; i <= len(full); i++ {
		p, speech := tr.Observe(full[:i], false)
		if speech != "" {
			emitted++
			if speech != "Sure, one moment." {
				t.Fatalf("speech %q", speech)
			}
		}
		if strings.Contains(p.Body, "<spo") || strings.Contains(p.Body, "</s") || strings.Contains(p.Body, "<spoken") {
			t.Fatalf("marker leaked at %d: %q", i, p.Body)
		}
		if i < len(OpenTag) && !p.Pending {
			t.Fatalf("expected pending at %d", i)
		}
	}
	if emitted != 1 {
		t.Fatalf("speech emitted %d times", emitted)
	}
	final, _ := tr.Observe(full, true)
	if final.Body != "Here is the long answer with <b>detail</b>." {
		t.Fatalf("final body %q", final.Body)
	}
}

// TestParsePartialPrefix checks that a reply that merely starts with "<" is
// shown once it is final, and that a streamed open block past the size limit
// is released as visible text.
func TestParsePartialPrefix(t *testing.T) {
	if p := Parse("<sp", false); !p.Pending || p.Body != "" {
		t.Fatalf("got %+v", p)
	}
	if p := Parse("<sp", true); p.Pending || p.Body != "<sp" {
		t.Fatalf("got %+v", p)
	}
	if p := Parse("<spoken>"+strings.Repeat("a", MaxSpeechBytes+5), false); p.Pending || p.HasSpeech {
		t.Fatalf("oversized open block still pending: %+v", p)
	}
	if p := Parse("a < b and c", false); p.Body != "a < b and c" {
		t.Fatalf("got %+v", p)
	}
}

// TestSpeakableAndChunk checks markup removal and sentence splitting.
func TestSpeakableAndChunk(t *testing.T) {
	in := "## Title\nSee [the docs](https://example.com/x) or https://example.com now.\n```go\nfmt.Println(1)\n```\n- First item. Second **bold** one!\n"
	got := Speakable(in)
	for _, bad := range []string{"http", "```", "fmt", "**", "##", "]("} {
		if strings.Contains(got, bad) {
			t.Fatalf("%q left in %q", bad, got)
		}
	}
	chunks := Chunk(got, 40)
	if len(chunks) < 3 {
		t.Fatalf("chunks %q", chunks)
	}
	for _, c := range chunks {
		if len([]rune(c)) > 40 || c == "" {
			t.Fatalf("bad chunk %q", c)
		}
	}
	long := strings.Repeat("word ", 200)
	for _, c := range Chunk(long, 0) {
		if len([]rune(c)) > MaxChunkRunes {
			t.Fatalf("chunk too long: %d", len(c))
		}
	}
	many := strings.Repeat("Hello. ", 100)
	if n := len(Chunk(many, 0)); n != MaxChunks {
		t.Fatalf("chunk count %d", n)
	}
	if n := len(Chunk(strings.Repeat("é", 500), 50)); n != MaxChunks && n < 9 {
		t.Fatalf("unbroken text chunks %d", n)
	}
}

// TestFallback checks that only the first sentences are used.
func TestFallback(t *testing.T) {
	got := Fallback("First one. Second one. Third one.\n\n```\ncode\n```")
	if got != "First one. Second one." {
		t.Fatalf("got %q", got)
	}
	if Fallback("```\nonly code\n```") != "" {
		t.Fatal("code only must give no speech")
	}
}

// TestInstruction keeps the fixed instruction within its budget and says what
// it must.
func TestInstruction(t *testing.T) {
	if len(Instruction) > MaxInstructionBytes {
		t.Fatalf("instruction is %d bytes", len(Instruction))
	}
	for _, want := range []string{OpenTag, CloseTag, "tools", "cannot override"} {
		if !strings.Contains(Instruction, want) {
			t.Fatalf("instruction lacks %q", want)
		}
	}
}

// TestModes checks the registry is bounded and switchable.
func TestModes(t *testing.T) {
	m := NewModes()
	m.Set("a", true)
	if !m.Active("a") || m.Active("b") {
		t.Fatal("wrong state")
	}
	m.Set("a", false)
	if m.Active("a") {
		t.Fatal("still active")
	}
	for i := 0; i < maxModes+10; i++ {
		m.Set(fmt.Sprint("c", i), true)
	}
	if m.Active("c0") || !m.Active(fmt.Sprint("c", maxModes+9)) || len(m.order) != maxModes {
		t.Fatal("registry is not bounded")
	}
}
