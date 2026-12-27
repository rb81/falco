// Package artifacts holds the binary results of a worker: generated images and
// audio. It decides what may be stored (a short allow-list, sniffed from the
// bytes, never from a claimed type), enforces the size and count caps, and
// stores and reads the blobs in SQLite. Artifacts are data only: nothing here
// or anywhere else ever executes or interprets them. See docs/artifacts.md.
package artifacts

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"
)

// Caps. MaxBytes is 8 MiB, not more, because the plugin runtime holds the
// base64 text of a provider reply (a third larger than the bytes) in its own
// memory, which is capped at 64 MiB for the few calls that ask for media.
const (
	// MaxBytes limits one artifact.
	MaxBytes = 8 << 20
	// MaxPerResult limits the artifacts of one worker result.
	MaxPerResult = 4
	// MaxAltBytes limits an artifact's description.
	MaxAltBytes = 512
)

// Kind says whether an artifact is shown as an image or played as audio.
type Kind string

// The two kinds of artifact.
const (
	Image Kind = "image"
	Audio Kind = "audio"
)

// Errors a caller can test with errors.Is.
var (
	// ErrNotAllowed means the bytes are not one of the allowed media types.
	ErrNotAllowed = errors.New("artifact type is not allowed")
	// ErrTooLarge means one artifact is empty or over MaxBytes.
	ErrTooLarge = errors.New("artifact size is out of range")
	// ErrTooMany means a result has more than MaxPerResult artifacts.
	ErrTooMany = errors.New("too many artifacts")
	// ErrNotFound means no artifact has the given ID.
	ErrNotFound = errors.New("artifact not found")
)

// Item is one artifact offered for storage: its bytes and a short description.
type Item struct {
	Data []byte
	Alt  string
}

// Meta describes a stored artifact without its bytes.
type Meta struct {
	ID        string `json:"id"`
	WorkerID  string `json:"worker_id"`
	ResultID  string `json:"result_id"`
	Kind      Kind   `json:"kind"`
	MIME      string `json:"mime"`
	Size      int    `json:"size"`
	SHA256    string `json:"sha256"`
	Alt       string `json:"alt"`
	CreatedAt string `json:"created_at"`
}

// idPattern is the shape of every artifact ID (32 hex characters).
var idPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

// ValidID reports whether id has the shape of an artifact ID. Checking the
// shape first keeps odd input out of queries and logs.
func ValidID(id string) bool { return idPattern.MatchString(id) }

// newID makes a random artifact ID.
func newID() (string, error) {
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("generate artifact ID: %w", err)
	}
	return hex.EncodeToString(raw), nil
}

// Sniff looks at the first bytes and returns the media type and kind, or
// ErrNotAllowed. Only the formats in the allow-list are recognised; SVG, HTML
// and anything else (including text) is refused, whatever a provider claimed.
func Sniff(data []byte) (string, Kind, error) {
	switch {
	case bytes.HasPrefix(data, []byte("\x89PNG\r\n\x1a\n")):
		return "image/png", Image, nil
	case bytes.HasPrefix(data, []byte{0xFF, 0xD8, 0xFF}):
		return "image/jpeg", Image, nil
	case bytes.HasPrefix(data, []byte("GIF87a")), bytes.HasPrefix(data, []byte("GIF89a")):
		return "image/gif", Image, nil
	case len(data) >= 12 && bytes.Equal(data[:4], []byte("RIFF")) && bytes.Equal(data[8:12], []byte("WEBP")):
		return "image/webp", Image, nil
	case len(data) >= 12 && bytes.Equal(data[:4], []byte("RIFF")) && bytes.Equal(data[8:12], []byte("WAVE")):
		return "audio/wav", Audio, nil
	case bytes.HasPrefix(data, []byte("OggS")):
		return "audio/ogg", Audio, nil
	case bytes.HasPrefix(data, []byte("fLaC")):
		return "audio/flac", Audio, nil
	case bytes.HasPrefix(data, []byte("ID3")):
		return "audio/mpeg", Audio, nil
	case len(data) >= 12 && bytes.Equal(data[4:8], []byte("ftyp")) && (bytes.Equal(data[8:12], []byte("M4A ")) || bytes.Equal(data[8:12], []byte("M4B "))):
		return "audio/mp4", Audio, nil
	case len(data) >= 2 && data[0] == 0xFF && data[1]&0xF6 == 0xF0:
		// ADTS frame header: sync bits, MPEG version bit free, layer bits 00.
		return "audio/aac", Audio, nil
	case len(data) >= 2 && data[0] == 0xFF && data[1]&0xE0 == 0xE0 && data[1]>>3&3 != 1 && data[1]>>1&3 != 0:
		// MPEG audio frame header: sync bits, valid version and layer.
		return "audio/mpeg", Audio, nil
	}
	return "", "", ErrNotAllowed
}

// Prepared is an artifact that passed every check and has its stored fields.
type Prepared struct {
	Meta Meta
	Data []byte
}

// Prepare checks a list of items and returns what to store. It enforces the
// count and size caps, sniffs each body and cleans the description. Any bad
// item rejects the whole list, so a result never keeps a partial set.
func Prepare(items []Item) ([]Prepared, error) {
	if len(items) > MaxPerResult {
		return nil, fmt.Errorf("%w: at most %d per result", ErrTooMany, MaxPerResult)
	}
	out := make([]Prepared, 0, len(items))
	for i, item := range items {
		if len(item.Data) < 1 || len(item.Data) > MaxBytes {
			return nil, fmt.Errorf("%w: item %d has %d bytes (limit %d)", ErrTooLarge, i+1, len(item.Data), MaxBytes)
		}
		mime, kind, err := Sniff(item.Data)
		if err != nil {
			return nil, fmt.Errorf("item %d: %w", i+1, err)
		}
		id, err := newID()
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256(item.Data)
		out = append(out, Prepared{
			Meta: Meta{ID: id, Kind: kind, MIME: mime, Size: len(item.Data), SHA256: hex.EncodeToString(sum[:]), Alt: cleanAlt(item.Alt)},
			Data: item.Data,
		})
	}
	return out, nil
}

// cleanAlt shortens a description to plain single-line text.
func cleanAlt(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || r == '[' || r == ']' {
			return ' '
		}
		return r
	}, strings.ToValidUTF8(s, ""))
	s = strings.Join(strings.Fields(s), " ")
	for len(s) > MaxAltBytes {
		_, n := utf8.DecodeLastRuneInString(s)
		s = s[:len(s)-n]
	}
	return s
}

// Reference is the line that names an artifact in a worker's output. The
// chat agent is told to copy the marker ![alt](artifact:ID) into its reply.
func Reference(m Meta) string {
	return fmt.Sprintf("artifact:%s (%s, %s, %d bytes)", m.ID, m.Kind, m.MIME, m.Size)
}

// FileName builds the download name of an artifact: a short ID plus an
// extension from the MIME type, so a saved audio or image opens in the right
// app. The MIME comes from the sniff allow-list, and the name is sanitized
// anyway so it can never inject header characters.
func FileName(id, mime string) string {
	ext := ""
	if i := strings.IndexByte(mime, '/'); i >= 0 {
		ext = mime[i+1:]
	}
	switch strings.ToLower(ext) {
	case "mpeg":
		ext = "mp3"
	case "jpeg":
		ext = "jpg"
	default:
		var b strings.Builder
		for _, r := range strings.ToLower(ext) {
			if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
				b.WriteRune(r)
			}
		}
		ext = b.String()
	}
	if ext == "" || len(ext) > 8 {
		ext = "bin"
	}
	short := id
	if len(short) > 8 {
		short = short[:8]
	}
	return "falco-" + short + "." + ext
}

// WAVFromPCM16 wraps raw 16-bit little-endian mono PCM in a WAV header, so a
// provider that streams bare samples yields a file a browser can play.
func WAVFromPCM16(pcm []byte, sampleRate int) ([]byte, error) {
	if sampleRate < 8000 || sampleRate > 192000 || len(pcm) == 0 || len(pcm)%2 != 0 || len(pcm) > MaxBytes-44 {
		return nil, fmt.Errorf("%w: invalid PCM audio", ErrNotAllowed)
	}
	h := make([]byte, 44, 44+len(pcm))
	copy(h[0:], "RIFF")
	binary.LittleEndian.PutUint32(h[4:], uint32(36+len(pcm)))
	copy(h[8:], "WAVEfmt ")
	binary.LittleEndian.PutUint32(h[16:], 16) // size of the format block
	binary.LittleEndian.PutUint16(h[20:], 1)  // PCM
	binary.LittleEndian.PutUint16(h[22:], 1)  // mono
	binary.LittleEndian.PutUint32(h[24:], uint32(sampleRate))
	binary.LittleEndian.PutUint32(h[28:], uint32(sampleRate*2)) // bytes per second
	binary.LittleEndian.PutUint16(h[32:], 2)                    // bytes per frame
	binary.LittleEndian.PutUint16(h[34:], 16)                   // bits per sample
	copy(h[36:], "data")
	binary.LittleEndian.PutUint32(h[40:], uint32(len(pcm)))
	return append(h, pcm...), nil
}
