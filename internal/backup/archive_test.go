package backup

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// flipByte changes one byte of the file at path.
func flipByte(t *testing.T, path string, offset int) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if offset >= len(raw) {
		t.Fatalf("offset %d beyond file size %d", offset, len(raw))
	}
	raw[offset] ^= 0xff
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestTamperCiphertext(t *testing.T) {
	_, path := createArchive(t, false, fastOptions)
	// Inside the first encrypted record, past the header and length prefix.
	flipByte(t, path, headerLen+4+100)
	if err := Verify(path, testPassphrase); !errors.Is(err, ErrInvalidArchive) {
		t.Errorf("Verify after tampering = %v, want ErrInvalidArchive", err)
	}
}

func TestTamperHeader(t *testing.T) {
	_, path := createArchive(t, false, fastOptions)
	// A salt byte changes the derived key, so the key check fails.
	flipByte(t, path, len(magic)+2+4+4+1)
	if _, err := Open(path, testPassphrase); !errors.Is(err, ErrWrongPassphrase) {
		t.Errorf("Open after salt tampering = %v, want ErrWrongPassphrase", err)
	}
	_, path2 := createArchive(t, false, fastOptions)
	flipByte(t, path2, 0) // magic
	if _, err := Open(path2, testPassphrase); !errors.Is(err, ErrInvalidArchive) {
		t.Errorf("Open after magic tampering = %v, want ErrInvalidArchive", err)
	}
}

func TestTruncated(t *testing.T) {
	_, path := createArchive(t, false, fastOptions)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	cuts := map[string]int{
		"mid first record":   headerLen + 100,
		"after header only":  headerLen,
		"terminator removed": len(raw) - tagLen - 4,
	}
	for label, cut := range cuts {
		truncated := filepath.Join(t.TempDir(), "cut.falco-backup")
		if err := os.WriteFile(truncated, raw[:cut], 0o600); err != nil {
			t.Fatal(err)
		}
		a, err := Open(truncated, testPassphrase)
		if err != nil {
			// A cut inside the header fails at Open; that is also correct.
			if !errors.Is(err, ErrInvalidArchive) {
				t.Errorf("%s: Open = %v, want ErrInvalidArchive", label, err)
			}
			continue
		}
		err = a.Extract(t.TempDir())
		_ = a.Close()
		if !errors.Is(err, ErrInvalidArchive) {
			t.Errorf("%s: Extract = %v, want ErrInvalidArchive", label, err)
		}
	}
}

func TestTrailingData(t *testing.T) {
	_, path := createArchive(t, false, fastOptions)
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte("garbage")); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	a, err := Open(path, testPassphrase)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if err := a.Extract(t.TempDir()); !errors.Is(err, ErrInvalidArchive) {
		t.Errorf("Extract with trailing data = %v, want ErrInvalidArchive", err)
	}
}

func TestUnknownVersion(t *testing.T) {
	_, path := createArchive(t, false, fastOptions)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	raw[len(magic)] = 0
	raw[len(magic)+1] = 2 // version 2
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(path, testPassphrase); !errors.Is(err, ErrUnsupportedVersion) {
		t.Errorf("Open with version 2 = %v, want ErrUnsupportedVersion", err)
	}
}

func TestExtractRefusesForeignEntries(t *testing.T) {
	dir := t.TempDir()
	good := []byte("create table t(x text); insert into t values ('hello');")
	key := bytes.Repeat([]byte{0x42}, masterKeyLen)

	// An entry outside the two allowed names.
	path := filepath.Join(dir, "evil"+Extension)
	buildArchive(t, path, testPassphrase, []archiveEntry{
		fileEntry(dbEntryName, good),
		fileEntry(keyEntryName, key),
		fileEntry("../../evil.txt", []byte("pwned")),
	})
	a, err := Open(path, testPassphrase)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Extract(t.TempDir()); !errors.Is(err, ErrInvalidArchive) {
		t.Errorf("Extract with foreign entry = %v, want ErrInvalidArchive", err)
	}
	_ = a.Close()

	// A duplicate entry.
	path = filepath.Join(dir, "dup"+Extension)
	buildArchive(t, path, testPassphrase, []archiveEntry{
		fileEntry(dbEntryName, good),
		fileEntry(dbEntryName, good),
		fileEntry(keyEntryName, key),
	})
	a, err = Open(path, testPassphrase)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Extract(t.TempDir()); !errors.Is(err, ErrInvalidArchive) {
		t.Errorf("Extract with duplicate entry = %v, want ErrInvalidArchive", err)
	}
	_ = a.Close()

	// A missing master key entry.
	path = filepath.Join(dir, "nokey"+Extension)
	buildArchive(t, path, testPassphrase, []archiveEntry{fileEntry(dbEntryName, good)})
	a, err = Open(path, testPassphrase)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Extract(t.TempDir()); !errors.Is(err, ErrInvalidArchive) {
		t.Errorf("Extract without the key entry = %v, want ErrInvalidArchive", err)
	}
	_ = a.Close()
}

func TestExtractRefusesExistingDestination(t *testing.T) {
	_, path := createArchive(t, false, fastOptions)
	out := t.TempDir()
	a, err := Open(path, testPassphrase)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Extract(out); err != nil {
		t.Fatal(err)
	}
	_ = a.Close()
	a, err = Open(path, testPassphrase)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if err := a.Extract(out); err == nil {
		t.Error("second Extract into the same directory succeeded, want an error")
	}
}

func TestVerifyDetectsCorruptDatabase(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "corrupt"+Extension)
	buildArchive(t, path, testPassphrase, []archiveEntry{
		fileEntry(dbEntryName, []byte("this is not a sqlite database")),
		fileEntry(keyEntryName, bytes.Repeat([]byte{0x42}, masterKeyLen)),
	})
	// The structure is fine, so Extract succeeds...
	a, err := Open(path, testPassphrase)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Extract(t.TempDir()); err != nil {
		t.Fatalf("Extract of a structurally valid archive: %v", err)
	}
	_ = a.Close()
	// ...but Verify runs the integrity check and refuses.
	if err := Verify(path, testPassphrase); !errors.Is(err, ErrInvalidArchive) {
		t.Errorf("Verify of a corrupt database = %v, want ErrInvalidArchive", err)
	}
}

func TestChunkBoundaries(t *testing.T) {
	// 2.5 MiB of content exercises several full records plus a partial final one.
	content := make([]byte, 2.5*chunkSize)
	for i := range content {
		content[i] = byte(i * 7)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "big"+Extension)
	buildArchive(t, path, testPassphrase, []archiveEntry{
		fileEntry(dbEntryName, content),
		fileEntry(keyEntryName, bytes.Repeat([]byte{0x42}, masterKeyLen)),
	})
	a, err := Open(path, testPassphrase)
	if err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	if err := a.Extract(out); err != nil {
		t.Fatalf("Extract: %v", err)
	}
	_ = a.Close()
	got, err := os.ReadFile(filepath.Join(out, dbEntryName))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, content) {
		t.Errorf("round-trip of %d bytes across chunk boundaries differs", len(content))
	}
}

func TestExtractedFilesAreOwnerOnly(t *testing.T) {
	_, path := createArchive(t, false, fastOptions)
	a, err := Open(path, testPassphrase)
	if err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	if err := a.Extract(out); err != nil {
		t.Fatal(err)
	}
	_ = a.Close()
	for _, name := range []string{dbEntryName, keyEntryName} {
		st, err := os.Stat(filepath.Join(out, name))
		if err != nil {
			t.Fatal(err)
		}
		if st.Mode().Perm() != 0o600 {
			t.Errorf("extracted %s mode = %o, want 600", name, st.Mode().Perm())
		}
	}
	st, err := os.Stat(filepath.Join(out, "keys"))
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o700 {
		t.Errorf("extracted keys directory mode = %o, want 700", st.Mode().Perm())
	}
}

func TestArchiveNameTimeIsUTC(t *testing.T) {
	// Names must not depend on the local timezone, or List ordering and the
	// one-time expiry would shift with it.
	local := time.Date(2026, 12, 25, 23, 30, 0, 0, time.FixedZone("TEST", 5*3600))
	name := Name(local, false)
	at, _, ok := ParseName(name)
	if !ok {
		t.Fatalf("ParseName(%q) failed", name)
	}
	if !at.Equal(local.UTC()) {
		t.Errorf("Name parsed back as %v, want %v", at, local.UTC())
	}
}
