// Tests for the artifact checks: allow-list sniffing, caps, descriptions and
// the PCM-to-WAV wrapper. The hostile inputs are the point.
package artifacts

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

// TestSniffAllowList checks each allowed type is recognised and others refused.
func TestSniffAllowList(t *testing.T) {
	ok := map[string]string{
		"\x89PNG\r\n\x1a\n....": "image/png", "\xff\xd8\xff\xe0": "image/jpeg", "GIF89a....": "image/gif",
		"RIFF\x00\x00\x00\x00WEBPVP8 ": "image/webp", "RIFF\x00\x00\x00\x00WAVEfmt ": "audio/wav",
		"OggS\x00": "audio/ogg", "fLaC\x00": "audio/flac", "ID3\x04": "audio/mpeg", "\xff\xfb\x90\x00": "audio/mpeg",
		"\x00\x00\x00\x1cftypM4A \x00": "audio/mp4", "\xff\xf1\x50\x80": "audio/aac",
	}
	for data, want := range ok {
		if got, _, err := Sniff([]byte(data)); err != nil || got != want {
			t.Errorf("%q: got %q, %v; want %q", data, got, err, want)
		}
	}
	bad := []string{
		`<svg xmlns="http://www.w3.org/2000/svg"></svg>`, `<?xml version="1.0"?><svg/>`, "<!doctype html><script>1</script>",
		"<html>", "plain text", "", "\x00\x00\x00\x1cftypisom\x00", "MZ\x90\x00", "#!/bin/sh\n", "%PDF-1.7",
	}
	for _, data := range bad {
		if _, _, err := Sniff([]byte(data)); !errors.Is(err, ErrNotAllowed) {
			t.Errorf("%q accepted: %v", data, err)
		}
	}
}

// TestPrepareCaps checks the size, count and content rules, and the metadata.
func TestPrepareCaps(t *testing.T) {
	png := append([]byte("\x89PNG\r\n\x1a\n"), 1, 2, 3)
	got, err := Prepare([]Item{{Data: png, Alt: "a\ncat [x]"}})
	if err != nil || len(got) != 1 {
		t.Fatalf("%v", err)
	}
	m := got[0].Meta
	if m.MIME != "image/png" || m.Kind != Image || m.Size != len(png) || len(m.SHA256) != 64 || !ValidID(m.ID) || m.Alt != "a cat x" {
		t.Fatalf("meta: %+v", m)
	}
	if _, err := Prepare([]Item{{Data: nil}}); !errors.Is(err, ErrTooLarge) {
		t.Errorf("empty: %v", err)
	}
	big := make([]byte, MaxBytes+1)
	copy(big, png)
	if _, err := Prepare([]Item{{Data: big}}); !errors.Is(err, ErrTooLarge) {
		t.Errorf("oversize: %v", err)
	}
	many := make([]Item, MaxPerResult+1)
	for i := range many {
		many[i] = Item{Data: png}
	}
	if _, err := Prepare(many); !errors.Is(err, ErrTooMany) {
		t.Errorf("over count: %v", err)
	}
	// One bad item rejects the whole set.
	if _, err := Prepare([]Item{{Data: png}, {Data: []byte("<svg/>")}}); !errors.Is(err, ErrNotAllowed) {
		t.Errorf("mixed set: %v", err)
	}
	long, _ := Prepare([]Item{{Data: png, Alt: strings.Repeat("é", 1000)}})
	if len(long[0].Meta.Alt) > MaxAltBytes {
		t.Errorf("alt not capped: %d", len(long[0].Meta.Alt))
	}
}

// TestWAVFromPCM16 checks the header and the refusal of bad input.
func TestWAVFromPCM16(t *testing.T) {
	pcm := bytes.Repeat([]byte{1, 0}, 100)
	wav, err := WAVFromPCM16(pcm, 24000)
	if err != nil || len(wav) != 44+len(pcm) {
		t.Fatalf("%v %d", err, len(wav))
	}
	if mime, _, err := Sniff(wav); err != nil || mime != "audio/wav" {
		t.Fatalf("sniff: %q %v", mime, err)
	}
	for _, c := range []struct {
		pcm  []byte
		rate int
	}{{nil, 24000}, {[]byte{1}, 24000}, {pcm, 10}, {pcm, 1 << 30}} {
		if _, err := WAVFromPCM16(c.pcm, c.rate); err == nil {
			t.Errorf("accepted %d bytes at %d Hz", len(c.pcm), c.rate)
		}
	}
}
