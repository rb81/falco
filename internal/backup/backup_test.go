package backup

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"
)

const testPassphrase = "correct horse battery staple"

// fastOptions keeps Argon2id cheap so the suite stays quick; one test uses the
// real defaults to prove they work end to end.
var fastOptions = Options{ArgonTime: 1, ArgonMemory: 8 * 1024, ArgonThreads: 1}

// testDataDir builds a data directory with a real database and a master key
// that passes secrets.ReadKeyFile's strict checks.
func testDataDir(t *testing.T) (string, *sql.DB) {
	t.Helper()
	dataDir := t.TempDir()
	keys := filepath.Join(dataDir, "keys")
	if err := os.MkdirAll(keys, 0o700); err != nil {
		t.Fatal(err)
	}
	key := make([]byte, masterKeyLen)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(keys, "master.key"), key, 0o600); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", "file:"+filepath.Join(dataDir, "falco.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE t(x TEXT)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO t VALUES ('hello')`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return dataDir, db
}

// createArchive makes one archive in a fresh backups directory.
func createArchive(t *testing.T, oneTime bool, o Options) (dir, path string) {
	t.Helper()
	dataDir, db := testDataDir(t)
	dir = filepath.Join(dataDir, "backups")
	name, err := Create(context.Background(), db, dataDir, dir, testPassphrase, oneTime, o)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	return dir, filepath.Join(dir, name)
}

// fileEntry wraps byte content as an archive entry.
func fileEntry(name string, content []byte) archiveEntry {
	return archiveEntry{
		name:    name,
		size:    int64(len(content)),
		modTime: time.Now(),
		open:    func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(content)), nil },
	}
}

// buildArchive writes a custom archive, for tests that need entries Create
// would never produce.
func buildArchive(t *testing.T, path, passphrase string, entries []archiveEntry) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := writeArchive(f, passphrase, entries, fastOptions); err != nil {
		t.Fatalf("writeArchive: %v", err)
	}
}

// readExtractedValue returns the single row of the test table in an extracted
// database.
func readExtractedValue(t *testing.T, dbPath string) string {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+dbPath+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var x string
	if err := db.QueryRow(`SELECT x FROM t`).Scan(&x); err != nil {
		t.Fatal(err)
	}
	return x
}

func TestCreateRoundTrip(t *testing.T) {
	dataDir, db := testDataDir(t)
	dir := filepath.Join(dataDir, "backups")
	name, err := Create(context.Background(), db, dataDir, dir, testPassphrase, false, fastOptions)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	at, oneTime, ok := ParseName(name)
	if !ok || oneTime {
		t.Fatalf("ParseName(%q) = %v, %v, %v", name, at, oneTime, ok)
	}
	path := filepath.Join(dir, name)
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Errorf("archive mode = %o, want 600", st.Mode().Perm())
	}
	infos, err := List(dir)
	if err != nil || len(infos) != 1 || infos[0].Name != name {
		t.Fatalf("List = %v, %v", infos, err)
	}
	if err := Verify(path, testPassphrase); err != nil {
		t.Fatalf("Verify: %v", err)
	}
	a, err := Open(path, testPassphrase)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	out := t.TempDir()
	if err := a.Extract(out); err != nil {
		t.Fatalf("Extract: %v", err)
	}
	_ = a.Close()
	gotKey, err := os.ReadFile(filepath.Join(out, keyEntryName))
	if err != nil {
		t.Fatal(err)
	}
	wantKey, err := os.ReadFile(filepath.Join(dataDir, "keys", "master.key"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotKey, wantKey) {
		t.Error("extracted master key differs from the original")
	}
	if got := readExtractedValue(t, filepath.Join(out, dbEntryName)); got != "hello" {
		t.Errorf("extracted database row = %q, want hello", got)
	}
}

func TestCreateOneTimeName(t *testing.T) {
	_, path := createArchive(t, true, fastOptions)
	_, oneTime, ok := ParseName(filepath.Base(path))
	if !ok || !oneTime {
		t.Errorf("ParseName(%q) oneTime = %v, ok = %v", filepath.Base(path), oneTime, ok)
	}
}

func TestDefaultOptionsRoundTrip(t *testing.T) {
	// One run with the real Argon2id defaults (3 iterations, 64 MiB, 4 threads)
	// proves the shipped parameters work end to end.
	_, path := createArchive(t, false, Options{})
	if err := Verify(path, testPassphrase); err != nil {
		t.Fatalf("Verify with default options: %v", err)
	}
}

func TestWrongPassphrase(t *testing.T) {
	_, path := createArchive(t, false, fastOptions)
	if _, err := Open(path, "wrong passphrase entirely"); !errors.Is(err, ErrWrongPassphrase) {
		t.Errorf("Open with wrong passphrase = %v, want ErrWrongPassphrase", err)
	}
	if err := Verify(path, "wrong passphrase entirely"); !errors.Is(err, ErrWrongPassphrase) {
		t.Errorf("Verify with wrong passphrase = %v, want ErrWrongPassphrase", err)
	}
}

func TestShortPassphrase(t *testing.T) {
	dataDir, db := testDataDir(t)
	dir := filepath.Join(dataDir, "backups")
	if _, err := Create(context.Background(), db, dataDir, dir, "short", false, fastOptions); !errors.Is(err, ErrShortPassphrase) {
		t.Errorf("Create with short passphrase = %v, want ErrShortPassphrase", err)
	}
	var buf bytes.Buffer
	if err := writeArchive(&buf, "short", []archiveEntry{fileEntry(dbEntryName, []byte("x"))}, fastOptions); !errors.Is(err, ErrShortPassphrase) {
		t.Errorf("writeArchive with short passphrase = %v, want ErrShortPassphrase", err)
	}
}

func TestFreeNameCollision(t *testing.T) {
	dir := t.TempDir()
	at := time.Date(2026, 12, 25, 14, 30, 58, 0, time.UTC)
	first, finalFirst, err := freeName(dir, at, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(finalFirst, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	second, _, err := freeName(dir, at, false)
	if err != nil {
		t.Fatal(err)
	}
	if first == second {
		t.Errorf("freeName returned the same name twice: %q", first)
	}
	if _, _, ok := ParseName(second); !ok {
		t.Errorf("ParseName(%q) failed on a suffixed name", second)
	}
}

func TestParseName(t *testing.T) {
	at := time.Date(2026, 12, 25, 14, 30, 58, 0, time.UTC)
	cases := []struct {
		name    string
		oneTime bool
		ok      bool
	}{
		{Name(at, false), false, true},
		{Name(at, true), true, true},
		{"falco-backup-scheduled-20261225-143058-2" + Extension, false, true},
		{"falco-backup-once-20261225-143058-99" + Extension, true, true},
		{"falco-backup-scheduled-20261225-143058.txt", false, false},
		{"falco-backup-weekly-20261225-143058" + Extension, false, false},
		{"falco-backup-scheduled-20261325-143058" + Extension, false, false},
		{"falco-backup-scheduled-20261225-143058-x" + Extension, false, false},
		{"random-file" + Extension, false, false},
		{"falco-backup-scheduled-20261225" + Extension, false, false},
	}
	for _, c := range cases {
		gotAt, gotOneTime, gotOK := ParseName(c.name)
		if gotOK != c.ok || gotOneTime != c.oneTime {
			t.Errorf("ParseName(%q) = %v, %v, %v; want ok=%v oneTime=%v", c.name, gotAt, gotOneTime, gotOK, c.ok, c.oneTime)
			continue
		}
		if c.ok && !gotAt.Equal(at) {
			t.Errorf("ParseName(%q) time = %v, want %v", c.name, gotAt, at)
		}
	}
}

func TestListMissingDir(t *testing.T) {
	infos, err := List(filepath.Join(t.TempDir(), "nope"))
	if err != nil || len(infos) != 0 {
		t.Errorf("List on missing dir = %v, %v; want empty, nil", infos, err)
	}
}

func TestListIgnoresForeignFiles(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"notes.txt", ".snapshot-123", "falco-backup-scheduled-20261225-143058.falco-backup"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	infos, err := List(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(infos) != 1 {
		t.Errorf("List returned %d archives, want 1", len(infos))
	}
}

func TestPurge(t *testing.T) {
	dir := t.TempDir()
	base := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	for i := 0; i < 5; i++ {
		name := Name(base.Add(time.Duration(i)*time.Second), false)
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// One-time archives do not count against the scheduled retention.
	once := Name(base, true)
	if err := os.WriteFile(filepath.Join(dir, once), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	removed, err := Purge(dir, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(removed) != 3 {
		t.Fatalf("Purge removed %d, want 3", len(removed))
	}
	infos, err := List(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(infos) != 3 {
		t.Fatalf("List after purge = %d archives, want 3 (2 scheduled + 1 one-time)", len(infos))
	}
	for _, in := range infos {
		if in.OneTime {
			continue
		}
		want := Name(base.Add(4*time.Second), false)
		want2 := Name(base.Add(3*time.Second), false)
		if in.Name != want && in.Name != want2 {
			t.Errorf("Purge kept %q, want one of the two newest", in.Name)
		}
	}
	if _, err := Purge(dir, 0); !errors.Is(err, ErrInvalid) {
		t.Errorf("Purge with keep=0 = %v, want ErrInvalid", err)
	}
	removed, err = Purge(dir, 5)
	if err != nil || removed != nil {
		t.Errorf("Purge with keep above count = %v, %v; want nil, nil", removed, err)
	}
}

func TestSweepOneTime(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	old := Name(now.Add(-8*24*time.Hour), true)
	recent := Name(now.Add(-24*time.Hour), true)
	scheduled := Name(now.Add(-30*24*time.Hour), false)
	for _, name := range []string{old, recent, scheduled} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	removed, err := SweepOneTime(dir, now, 7*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if len(removed) != 1 || removed[0] != old {
		t.Errorf("SweepOneTime removed %v, want [%s]", removed, old)
	}
	if _, err := os.Stat(filepath.Join(dir, recent)); err != nil {
		t.Errorf("recent one-time archive was removed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, scheduled)); err != nil {
		t.Errorf("scheduled archive was removed by the one-time sweep: %v", err)
	}
	if _, err := SweepOneTime(dir, now, 0); !errors.Is(err, ErrInvalid) {
		t.Errorf("SweepOneTime with maxAge=0 = %v, want ErrInvalid", err)
	}
}

func TestSnapshotRefusesExistingDestination(t *testing.T) {
	_, db := testDataDir(t)
	dest := filepath.Join(t.TempDir(), "exists.db")
	if err := os.WriteFile(dest, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Snapshot(context.Background(), db, dest); err == nil {
		t.Error("Snapshot onto an existing file succeeded, want an error")
	}
}
