// This file implements the encrypted archive format: a plaintext header that
// carries the key-derivation parameters and a key check, then a stream of
// independently authenticated chunks. Chunking keeps large databases out of
// memory, and the terminator record makes truncation detectable. See
// docs/backup.md for the format description.
package backup

import (
	"archive/tar"
	"bufio"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/crypto/argon2"
	_ "modernc.org/sqlite" // registers the "sqlite" driver for Verify's integrity check
)

const (
	magic           = "FALCO-BACKUP"
	saltLen         = 16
	nonceLen        = 12
	keyCheckLen     = 16
	tagLen          = 16 // AES-GCM tag size
	headerLen       = len(magic) + 2 + 4 + 4 + 1 + saltLen + nonceLen + keyCheckLen
	chunkSize       = 1 << 20 // plaintext bytes per encrypted record
	maxRecordCipher = chunkSize + tagLen
	// MaxArchiveBytes bounds the plaintext an archive may carry (the Library
	// quota alone is 2 GiB, so 8 GiB leaves headroom without allowing abuse).
	// It also bounds restore uploads.
	MaxArchiveBytes = 8 << 30
	// Key-derivation bounds a reader enforces, so a crafted header cannot make
	// the KDF allocate unbounded memory or run unbounded iterations.
	maxKDFTime    = 32
	maxKDFMemory  = 1 << 20 // KiB, that is 1 GiB
	maxKDFThreads = 64

	dbEntryName  = "falco.db"
	keyEntryName = "keys/master.key"
	// keyCheckMessage is authenticated with the derived key and stored in the
	// header, so a wrong passphrase fails at Open with a clear error instead of
	// surfacing later as a chunk authentication failure.
	keyCheckMessage = "FALCO-BACKUP key check v1"
)

// header is the plaintext prefix of an archive. It is authenticated as the
// associated data of every chunk, so altering it breaks decryption.
type header struct {
	version    uint16
	kdfTime    uint32
	kdfMemory  uint32 // KiB
	kdfThreads uint8
	salt       [saltLen]byte
	nonce      [nonceLen]byte
	keyCheck   [keyCheckLen]byte
}

// marshal serializes the header to its fixed-width byte form.
func (h *header) marshal() []byte {
	raw := make([]byte, 0, headerLen)
	raw = append(raw, magic...)
	var b [4]byte
	binary.BigEndian.PutUint16(b[:2], h.version)
	raw = append(raw, b[:2]...)
	binary.BigEndian.PutUint32(b[:], h.kdfTime)
	raw = append(raw, b[:]...)
	binary.BigEndian.PutUint32(b[:], h.kdfMemory)
	raw = append(raw, b[:]...)
	raw = append(raw, h.kdfThreads)
	raw = append(raw, h.salt[:]...)
	raw = append(raw, h.nonce[:]...)
	raw = append(raw, h.keyCheck[:]...)
	return raw
}

// parseHeader reads and validates a header, refusing unknown versions and
// out-of-range key-derivation parameters.
func parseHeader(raw []byte) (*header, error) {
	if len(raw) != headerLen {
		return nil, fmt.Errorf("%w: header has %d bytes, want %d", ErrInvalidArchive, len(raw), headerLen)
	}
	if string(raw[:len(magic)]) != magic {
		return nil, fmt.Errorf("%w: not a Falco backup archive", ErrInvalidArchive)
	}
	h := &header{}
	off := len(magic)
	h.version = binary.BigEndian.Uint16(raw[off:])
	off += 2
	if h.version != FormatVersion {
		return nil, fmt.Errorf("%w: %d", ErrUnsupportedVersion, h.version)
	}
	h.kdfTime = binary.BigEndian.Uint32(raw[off:])
	off += 4
	h.kdfMemory = binary.BigEndian.Uint32(raw[off:])
	off += 4
	h.kdfThreads = raw[off]
	off++
	copy(h.salt[:], raw[off:off+saltLen])
	off += saltLen
	copy(h.nonce[:], raw[off:off+nonceLen])
	off += nonceLen
	copy(h.keyCheck[:], raw[off:off+keyCheckLen])
	if h.kdfTime < 1 || h.kdfTime > maxKDFTime ||
		h.kdfMemory < 32 || h.kdfMemory > maxKDFMemory ||
		h.kdfThreads < 1 || h.kdfThreads > maxKDFThreads {
		return nil, fmt.Errorf("%w: key-derivation parameters out of range", ErrInvalidArchive)
	}
	return h, nil
}

// deriveKey runs Argon2id with the header's parameters.
func deriveKey(passphrase string, h *header) []byte {
	return argon2.IDKey([]byte(passphrase), h.salt[:], h.kdfTime, h.kdfMemory, h.kdfThreads, 32)
}

// keyCheckSum authenticates the derived key against the header's key check.
func keyCheckSum(key []byte) [keyCheckLen]byte {
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(keyCheckMessage))
	sum := mac.Sum(nil)
	var out [keyCheckLen]byte
	copy(out[:], sum)
	return out
}

// newGCM builds the AES-256-GCM used for every chunk.
func newGCM(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("backup: cipher: %w", err)
	}
	return cipher.NewGCM(block)
}

// nonceFor derives the record nonce: the random base nonce with its last four
// bytes XORed with the record counter, so every record uses a unique nonce.
func nonceFor(base []byte, counter uint32) []byte {
	n := make([]byte, nonceLen)
	copy(n, base)
	binary.BigEndian.PutUint32(n[8:], binary.BigEndian.Uint32(n[8:])^counter)
	return n
}

// archiveEntry is one file inside an archive.
type archiveEntry struct {
	name    string
	size    int64
	modTime time.Time
	open    func() (io.ReadCloser, error)
}

// writeArchive writes the header and the encrypted chunk stream of the given
// entries to w. Entry names are validated on read (Extract), not here.
func writeArchive(w io.Writer, passphrase string, entries []archiveEntry, o Options) error {
	if err := checkPassphrase(passphrase); err != nil {
		return err
	}
	if len(entries) == 0 {
		return fmt.Errorf("%w: an archive needs at least one entry", ErrInvalid)
	}
	t, m, th := o.params()
	h := &header{version: FormatVersion, kdfTime: t, kdfMemory: m, kdfThreads: th}
	if _, err := rand.Read(h.salt[:]); err != nil {
		return fmt.Errorf("backup: salt: %w", err)
	}
	if _, err := rand.Read(h.nonce[:]); err != nil {
		return fmt.Errorf("backup: nonce: %w", err)
	}
	key := deriveKey(passphrase, h)
	h.keyCheck = keyCheckSum(key)
	gcm, err := newGCM(key)
	if err != nil {
		return err
	}
	raw := h.marshal()
	if _, err := w.Write(raw); err != nil {
		return fmt.Errorf("backup: write header: %w", err)
	}
	cw := &chunkWriter{w: w, gcm: gcm, aad: raw, base: h.nonce[:]}
	tw := tar.NewWriter(cw)
	for _, e := range entries {
		if e.size < 0 {
			return fmt.Errorf("%w: entry %q has no size", ErrInvalid, e.name)
		}
		hdr := &tar.Header{
			Name:     e.name,
			Mode:     0o600,
			Size:     e.size,
			ModTime:  e.modTime.UTC(),
			Typeflag: tar.TypeReg,
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return fmt.Errorf("backup: write entry %q: %w", e.name, err)
		}
		r, err := e.open()
		if err != nil {
			return fmt.Errorf("backup: open entry %q: %w", e.name, err)
		}
		_, copyErr := io.Copy(tw, r)
		closeErr := r.Close()
		if copyErr != nil {
			return fmt.Errorf("backup: write entry %q: %w", e.name, copyErr)
		}
		if closeErr != nil {
			return fmt.Errorf("backup: close entry %q: %w", e.name, closeErr)
		}
	}
	if err := tw.Close(); err != nil {
		return fmt.Errorf("backup: finish tar: %w", err)
	}
	if err := cw.finish(); err != nil {
		return fmt.Errorf("backup: finish archive: %w", err)
	}
	return nil
}

// chunkWriter turns a plaintext stream into length-prefixed authenticated
// records of at most chunkSize plaintext bytes each.
type chunkWriter struct {
	w       io.Writer
	gcm     cipher.AEAD
	aad     []byte
	base    []byte
	counter uint32
	buf     []byte
	written int64
}

func (c *chunkWriter) Write(p []byte) (int, error) {
	c.written += int64(len(p))
	if c.written > MaxArchiveBytes {
		return 0, fmt.Errorf("%w: archive exceeds the size limit", ErrInvalidArchive)
	}
	total := len(p)
	for len(p) > 0 {
		room := chunkSize - len(c.buf)
		n := len(p)
		if n > room {
			n = room
		}
		c.buf = append(c.buf, p[:n]...)
		p = p[n:]
		if len(c.buf) == chunkSize {
			if err := c.flushRecord(); err != nil {
				return 0, err
			}
		}
	}
	return total, nil
}

// flushRecord encrypts the buffered chunk as one record.
func (c *chunkWriter) flushRecord() error {
	ct := c.gcm.Seal(nil, nonceFor(c.base, c.counter), c.buf, c.aad)
	var lenBuf [4]byte
	binary.BigEndian.PutUint32(lenBuf[:], uint32(len(ct)))
	if _, err := c.w.Write(lenBuf[:]); err != nil {
		return err
	}
	if _, err := c.w.Write(ct); err != nil {
		return err
	}
	c.counter++
	c.buf = c.buf[:0]
	return nil
}

// finish flushes the last partial chunk and writes the terminator: a
// zero-length record whose tag authenticates the empty plaintext under the
// next counter, so a stream cut short always fails to verify.
func (c *chunkWriter) finish() error {
	if len(c.buf) > 0 {
		if err := c.flushRecord(); err != nil {
			return err
		}
	}
	tag := c.gcm.Seal(nil, nonceFor(c.base, c.counter), nil, c.aad)
	var lenBuf [4]byte
	if _, err := c.w.Write(lenBuf[:]); err != nil {
		return err
	}
	if _, err := c.w.Write(tag); err != nil {
		return err
	}
	c.counter++
	return nil
}

// chunkReader reverses chunkWriter, verifying every record and the terminator.
type chunkReader struct {
	r       io.Reader
	gcm     cipher.AEAD
	aad     []byte
	base    []byte
	counter uint32
	cur     []byte
	done    bool
}

func (c *chunkReader) Read(p []byte) (int, error) {
	for len(c.cur) == 0 {
		if c.done {
			return 0, io.EOF
		}
		var lenBuf [4]byte
		if _, err := io.ReadFull(c.r, lenBuf[:]); err != nil {
			// A well-formed stream ends with the terminator record, so a bare
			// EOF here means the archive was cut short.
			return 0, fmt.Errorf("%w: truncated archive", ErrInvalidArchive)
		}
		n := binary.BigEndian.Uint32(lenBuf[:])
		if n == 0 {
			if err := c.readTerminator(); err != nil {
				return 0, err
			}
			continue
		}
		if n > maxRecordCipher {
			return 0, fmt.Errorf("%w: record of %d bytes exceeds the limit", ErrInvalidArchive, n)
		}
		ct := make([]byte, n)
		if _, err := io.ReadFull(c.r, ct); err != nil {
			return 0, fmt.Errorf("%w: truncated record", ErrInvalidArchive)
		}
		pt, err := c.gcm.Open(nil, nonceFor(c.base, c.counter), ct, c.aad)
		if err != nil {
			return 0, fmt.Errorf("%w: record authentication failed", ErrInvalidArchive)
		}
		c.counter++
		c.cur = pt
	}
	n := copy(p, c.cur)
	c.cur = c.cur[n:]
	return n, nil
}

// readTerminator verifies the final record and refuses any trailing bytes.
func (c *chunkReader) readTerminator() error {
	tag := make([]byte, tagLen)
	if _, err := io.ReadFull(c.r, tag); err != nil {
		return fmt.Errorf("%w: truncated terminator", ErrInvalidArchive)
	}
	if _, err := c.gcm.Open(nil, nonceFor(c.base, c.counter), tag, c.aad); err != nil {
		return fmt.Errorf("%w: terminator authentication failed", ErrInvalidArchive)
	}
	c.counter++
	var one [1]byte
	m, err := c.r.Read(one[:])
	if m > 0 || err == nil {
		return fmt.Errorf("%w: trailing data after the terminator", ErrInvalidArchive)
	}
	if !errors.Is(err, io.EOF) {
		return fmt.Errorf("backup: read after terminator: %w", err)
	}
	c.done = true
	return nil
}

// Archive is one open, passphrase-checked archive. It is single-use: Extract
// reads the stream once.
type Archive struct {
	f    *os.File
	gcm  cipher.AEAD
	aad  []byte
	base []byte
}

// Open reads the header, derives the key and checks it against the header's
// key check, so a wrong passphrase fails here with ErrWrongPassphrase.
func Open(path, passphrase string) (*Archive, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("backup: open archive: %w", err)
	}
	raw := make([]byte, headerLen)
	if _, err := io.ReadFull(f, raw); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("%w: unreadable header", ErrInvalidArchive)
	}
	h, err := parseHeader(raw)
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	key := deriveKey(passphrase, h)
	sum := keyCheckSum(key)
	if subtle.ConstantTimeCompare(sum[:], h.keyCheck[:]) != 1 {
		_ = f.Close()
		return nil, ErrWrongPassphrase
	}
	gcm, err := newGCM(key)
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	return &Archive{f: f, gcm: gcm, aad: raw, base: h.nonce[:]}, nil
}

// Close releases the archive file.
func (a *Archive) Close() error { return a.f.Close() }

// stream returns the decrypted plaintext stream, verifying records and the
// terminator as they are read.
func (a *Archive) stream() *chunkReader {
	return &chunkReader{r: bufio.NewReader(a.f), gcm: a.gcm, aad: a.aad, base: a.base}
}

// Extract writes the archive's entries into destDir (created owner-only),
// refusing any entry other than the database and the master key, duplicates,
// non-regular files and existing destination files. The chunk stream is drained
// after the tar end marker so the terminator is always verified.
func (a *Archive) Extract(destDir string) error {
	if err := os.MkdirAll(destDir, 0o700); err != nil {
		return fmt.Errorf("backup: create staging directory: %w", err)
	}
	sr := a.stream()
	tr := tar.NewReader(sr)
	seen := map[string]bool{}
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("backup: read archive: %w", err)
		}
		var dest string
		switch hdr.Name {
		case dbEntryName:
			dest = filepath.Join(destDir, dbEntryName)
		case keyEntryName:
			if err := os.MkdirAll(filepath.Join(destDir, "keys"), 0o700); err != nil {
				return fmt.Errorf("backup: create keys directory: %w", err)
			}
			dest = filepath.Join(destDir, keyEntryName)
		default:
			return fmt.Errorf("%w: unexpected entry %q", ErrInvalidArchive, hdr.Name)
		}
		if hdr.Typeflag != tar.TypeReg {
			return fmt.Errorf("%w: entry %q is not a regular file", ErrInvalidArchive, hdr.Name)
		}
		if seen[hdr.Name] {
			return fmt.Errorf("%w: duplicate entry %q", ErrInvalidArchive, hdr.Name)
		}
		if hdr.Size < 0 || hdr.Size > MaxArchiveBytes {
			return fmt.Errorf("%w: entry %q has an invalid size", ErrInvalidArchive, hdr.Name)
		}
		out, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return fmt.Errorf("backup: create %s: %w", hdr.Name, err)
		}
		_, copyErr := io.Copy(out, tr)
		if copyErr == nil {
			copyErr = out.Sync()
		}
		closeErr := out.Close()
		if copyErr != nil {
			return fmt.Errorf("backup: extract %q: %w", hdr.Name, copyErr)
		}
		if closeErr != nil {
			return fmt.Errorf("backup: close %q: %w", hdr.Name, closeErr)
		}
		seen[hdr.Name] = true
	}
	// tar stops at its own end marker; drain the rest so the terminator record
	// is verified and trailing data is refused.
	if _, err := io.Copy(io.Discard, sr); err != nil {
		return fmt.Errorf("backup: finish archive: %w", err)
	}
	for _, name := range []string{dbEntryName, keyEntryName} {
		if !seen[name] {
			return fmt.Errorf("%w: missing entry %q", ErrInvalidArchive, name)
		}
	}
	return nil
}

// Verify decrypts the whole archive into a temporary directory, checks the
// master key's size and runs SQLite's integrity_check on the snapshot, without
// applying migrations. It writes nothing outside the temporary directory.
func Verify(path, passphrase string) error {
	a, err := Open(path, passphrase)
	if err != nil {
		return err
	}
	defer a.Close()
	tmp, err := os.MkdirTemp("", "falco-backup-verify-*")
	if err != nil {
		return fmt.Errorf("backup: verify temp directory: %w", err)
	}
	defer os.RemoveAll(tmp)
	if err := a.Extract(tmp); err != nil {
		return err
	}
	return checkExtracted(tmp)
}

// checkExtracted validates a materialized archive: the master key has the
// expected size and the snapshot passes SQLite's integrity_check, opened
// read-only without applying migrations.
func checkExtracted(dir string) error {
	st, err := os.Stat(filepath.Join(dir, keyEntryName))
	if err != nil || st.Size() != masterKeyLen {
		return fmt.Errorf("%w: master key has the wrong size", ErrInvalidArchive)
	}
	abs, err := filepath.Abs(filepath.Join(dir, dbEntryName))
	if err != nil {
		return fmt.Errorf("backup: resolve snapshot path: %w", err)
	}
	dsn := (&url.URL{Scheme: "file", Path: abs}).String() + "?mode=ro"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return fmt.Errorf("backup: open snapshot: %w", err)
	}
	defer db.Close()
	var result string
	if err := db.QueryRow(`PRAGMA integrity_check`).Scan(&result); err != nil {
		return fmt.Errorf("%w: integrity check failed: %v", ErrInvalidArchive, err)
	}
	if result != "ok" {
		return fmt.Errorf("%w: integrity check: %s", ErrInvalidArchive, result)
	}
	return nil
}
