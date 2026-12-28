// Tests for the Library's media support: images and audio on the artifact
// allow-list are kept for their bytes, stored ready at once, never queued for
// conversion and not searchable; anything else binary is still refused.
package library

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"falco/internal/docconv"
)

// testPNG is a PNG by its magic bytes, which is all the sniff allow-list
// checks; the Library never decodes media.
var testPNG = append([]byte("\x89PNG\r\n\x1a\n"), 1, 2, 3, 4)

// testWAV is a WAV by its header: RIFF, a size field, then WAVE.
var testWAV = append([]byte("RIFF\x24\x00\x00\x00WAVE"), 5, 6, 7, 8)

// TestMediaUploadReadyAtOnce checks a media upload is stored ready with its
// sniffed format, keeps its bytes, has no text and needs no conversion.
func TestMediaUploadReadyAtOnce(t *testing.T) {
	ctx := context.Background()
	s, _ := open(t)
	f, dup, err := s.Add(ctx, "cat.png", testPNG, "")
	if err != nil || dup {
		t.Fatalf("add media: dup %v err %v", dup, err)
	}
	if f.Status != StatusReady || f.Format != "image/png" || f.Author != AuthorUser || f.TextBytes != 0 {
		t.Fatalf("media file = %+v", f)
	}
	// The indexer has nothing to convert for a media file.
	if busy, err := s.Step(ctx); err != nil || busy {
		t.Fatalf("indexer step for media: busy %v err %v", busy, err)
	}
	// The original bytes come back whole.
	_, data, err := s.Original(ctx, f.ID)
	if err != nil || !bytes.Equal(data, testPNG) {
		t.Fatalf("original: %d bytes, %v", len(data), err)
	}
	// There is no text to read.
	if _, err := s.Read(ctx, Visible{All: true}, f.ID, 1, 1); !errors.Is(err, ErrNoText) {
		t.Fatalf("read media: %v", err)
	}
	// Re-indexing a media file changes nothing and succeeds.
	if err := s.Reindex(ctx, f.ID); err != nil {
		t.Fatalf("reindex media: %v", err)
	}
	if f, err = s.Get(ctx, f.ID); err != nil || f.Status != StatusReady {
		t.Fatalf("after reindex: %+v %v", f, err)
	}
	// The same bytes again are a duplicate, not a second file.
	again, dup, err := s.Add(ctx, "cat.png", testPNG, "")
	if err != nil || !dup || again.ID != f.ID {
		t.Fatalf("duplicate media: id %q dup %v err %v", again.ID, dup, err)
	}
}

// TestMediaAudio checks an audio upload is kept like an image.
func TestMediaAudio(t *testing.T) {
	ctx := context.Background()
	s, _ := open(t)
	f, _, err := s.Add(ctx, "sound.wav", testWAV, "")
	if err != nil {
		t.Fatalf("add audio: %v", err)
	}
	if f.Status != StatusReady || f.Format != "audio/wav" {
		t.Fatalf("audio file = %+v", f)
	}
	if !IsMedia(f.Format) || IsMedia("pdf") || IsMedia("text") {
		t.Fatalf("IsMedia(%q) wrong", f.Format)
	}
}

// TestMediaVideo checks uploads accept the supported video containers and
// re-indexing never queues a stored video for text extraction.
func TestMediaVideo(t *testing.T) {
	ctx := context.Background()
	s, _ := open(t)
	for format, data := range map[string]string{
		"video/mp4":  "\x00\x00\x00\x18ftypisom\x00\x00\x02\x00isommp41",
		"video/webm": "\x1a\x45\xdf\xa3\x87\x42\x82\x84webm",
	} {
		f, dup, err := s.Add(ctx, "clip.bin", []byte(data), "")
		if err != nil || dup || f.Status != StatusReady || f.Format != format || !IsMedia(f.Format) {
			t.Fatalf("add %s: file %+v, duplicate %v, error %v", format, f, dup, err)
		}
		if err := s.Reindex(ctx, f.ID); err != nil {
			t.Fatal(err)
		}
		saved, err := s.Get(ctx, f.ID)
		if err != nil || saved.Status != StatusReady || saved.TextBytes != 0 {
			t.Fatalf("re-index %s: file %+v, error %v", format, saved, err)
		}
	}
}

// TestMediaNotSearchable checks a media file produces no search hits: it has
// no text, so there is nothing to find.
func TestMediaNotSearchable(t *testing.T) {
	ctx := context.Background()
	s, _ := open(t)
	if _, _, err := s.Add(ctx, "cat.png", testPNG, ""); err != nil {
		t.Fatal(err)
	}
	page, err := s.Search(ctx, Visible{All: true}, "cat", 0, 10, "keyword")
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	for _, hit := range page.Hits {
		if hit.Name == "cat.png" {
			t.Fatalf("media file appeared in search: %+v", hit)
		}
	}
}

// TestMediaAddFileForAgent checks the agent can save generated media (marked
// as its own) while unsupported binary bytes are still refused for everyone.
func TestMediaAddFileForAgent(t *testing.T) {
	ctx := context.Background()
	s, _ := open(t)
	f, dup, err := s.AddFileForAgent(ctx, "cat.png", testPNG)
	if err != nil || dup {
		t.Fatalf("agent media: dup %v err %v", dup, err)
	}
	if f.Author != AuthorAgent || f.Status != StatusReady || f.Format != "image/png" {
		t.Fatalf("agent media file = %+v", f)
	}
	// Bytes that are neither a document nor allowed media are refused.
	bad := []byte{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11}
	if _, _, err := s.AddFileForAgent(ctx, "x.bin", bad); !errors.Is(err, docconv.ErrUnsupported) {
		t.Fatalf("agent unsupported bytes: %v", err)
	}
	if _, _, err := s.Add(ctx, "x.bin", bad, ""); !errors.Is(err, docconv.ErrUnsupported) {
		t.Fatalf("user unsupported bytes: %v", err)
	}
}
