// These tests exercise secret storage, key handling and corruption failures.
package secrets

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"database/sql/driver"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"modernc.org/sqlite"
)

// fixture creates isolated on-disk database and key locations for a test.
func fixture(t *testing.T) (string, string) {
	t.Helper()
	dir := ".secrets-test-" + rand.Text()
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Error(err)
		}
	})
	keyDir := filepath.Join(dir, "keys")
	if err := os.Mkdir(keyDir, 0700); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(dir, "data.db"), filepath.Join(keyDir, "key")
}

// database opens a file-backed SQLite connection with a bounded busy wait.
func database(t *testing.T, path string) *sql.DB {
	t.Helper()
	absolute, err := filepath.Abs(path)
	if err != nil {
		t.Fatal(err)
	}
	dsn := (&url.URL{Scheme: "file", Path: absolute}).String() + "?_pragma=busy_timeout(5000)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	return db
}

// checkingConnector wraps SQLite so tests can detect large values returned by it.
type checkingConnector struct {
	dsn    string
	leaked *atomic.Bool
}

// Connect opens a connection that inspects returned query columns.
func (c checkingConnector) Connect(context.Context) (driver.Conn, error) {
	conn, err := (&sqlite.Driver{}).Open(c.dsn)
	if err != nil {
		return nil, err
	}
	return checkingConn{Conn: conn, leaked: c.leaked}, nil
}

// Driver identifies the SQLite driver used by the connector.
func (c checkingConnector) Driver() driver.Driver { return &sqlite.Driver{} }

// checkingConn intercepts reads while preserving the original connection methods.
type checkingConn struct {
	driver.Conn
	leaked *atomic.Bool
}

// QueryContext wraps rows so oversized returned data is visible to the test.
func (c checkingConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	rows, err := c.Conn.(driver.QueryerContext).QueryContext(ctx, query, args)
	if err != nil {
		return nil, err
	}
	return checkingRows{Rows: rows, leaked: c.leaked}, nil
}

// checkingRows observes the values SQLite returns to database/sql.
type checkingRows struct {
	driver.Rows
	leaked *atomic.Bool
}

// Next flags oversized text or blob columns before forwarding them.
func (r checkingRows) Next(dest []driver.Value) error {
	err := r.Rows.Next(dest)
	for _, value := range dest {
		switch v := value.(type) {
		case []byte:
			if len(v) > maxValueBytes+28 {
				r.leaked.Store(true)
			}
		case string:
			if len(v) > maxValueBytes+28 {
				r.leaked.Store(true)
			}
		}
	}
	return err
}

// TestLifecycle verifies encryption, rotation, scoped access, deletion and restart.
func TestLifecycle(t *testing.T) {
	ctx := context.Background()
	path, key := fixture(t)
	db := database(t, path)
	store, err := Initialize(ctx, db, key)
	if err != nil {
		t.Fatal(err)
	}
	secret := []byte("example credential")
	if err := store.Set(ctx, "provider", "api_key", secret); err != nil {
		t.Fatal(err)
	}
	if err := store.Set(ctx, "mcp", "api_key", []byte("different")); err != nil {
		t.Fatal(err)
	}
	var ciphertext []byte
	if err := db.QueryRow(`SELECT value FROM secrets_values WHERE scope='provider'`).Scan(&ciphertext); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(ciphertext, secret) {
		t.Fatal("plaintext found in encrypted record")
	}
	if err := store.Set(ctx, "provider", "api_key", secret); err != nil {
		t.Fatal(err)
	}
	var next []byte
	if err := db.QueryRow(`SELECT value FROM secrets_values WHERE scope='provider'`).Scan(&next); err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(ciphertext, next) {
		t.Fatal("identical writes reused ciphertext")
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db = database(t, path)
	store, err = Open(ctx, db, key)
	if err != nil {
		t.Fatal(err)
	}
	got, err := store.Get(ctx, "provider", "api_key")
	if err != nil || !bytes.Equal(got, secret) {
		t.Fatalf("reopened value = %q, %v", got, err)
	}
	if err := store.Set(ctx, "provider", "api_key", []byte("new value")); err != nil {
		t.Fatal(err)
	}
	got, err = store.Get(ctx, "provider", "api_key")
	if err != nil || string(got) != "new value" {
		t.Fatalf("rotated value = %q, %v", got, err)
	}
	got, err = store.Get(ctx, "mcp", "api_key")
	if err != nil || string(got) != "different" {
		t.Fatalf("scoped value = %q, %v", got, err)
	}
	if err := store.Delete(ctx, "provider", "api_key"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Get(ctx, "provider", "api_key"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted value: %v", err)
	}
	if err := store.Delete(ctx, "provider", "api_key"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("delete missing value: %v", err)
	}
}

// TestTampering rejects modified, truncated and relocated encrypted values.
func TestTampering(t *testing.T) {
	ctx := context.Background()
	path, key := fixture(t)
	db := database(t, path)
	store, err := Initialize(ctx, db, key)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Set(ctx, "ab", "c", []byte("value")); err != nil {
		t.Fatal(err)
	}
	var original []byte
	if err := db.QueryRow(`SELECT value FROM secrets_values WHERE scope='ab'`).Scan(&original); err != nil {
		t.Fatal(err)
	}
	modified := bytes.Clone(original)
	modified[len(modified)-1] ^= 1
	for _, value := range [][]byte{modified, original[:2]} {
		if _, err := db.Exec(`UPDATE secrets_values SET value=? WHERE scope='ab'`, value); err != nil {
			t.Fatal(err)
		}
		if _, err := store.Get(ctx, "ab", "c"); !errors.Is(err, ErrAuthentication) {
			t.Fatalf("tampered record: %v", err)
		}
	}
	if _, err := db.Exec(`INSERT INTO secrets_values(scope, name, value) VALUES('a', 'bc', ?)`, original); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Get(ctx, "a", "bc"); !errors.Is(err, ErrAuthentication) {
		t.Fatalf("relocated record: %v", err)
	}
	if _, err := db.Exec(`UPDATE secrets_metadata SET key_check=zeroblob(32)`); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(ctx, db, key); !errors.Is(err, ErrAuthentication) {
		t.Fatalf("tampered key check: %v", err)
	}
}

// TestBoundedReads checks corrupt data is rejected before SQLite returns it to Go.
func TestBoundedReads(t *testing.T) {
	ctx := context.Background()
	path, key := fixture(t)
	db := database(t, path)
	store, err := Initialize(ctx, db, key)
	if err != nil {
		t.Fatal(err)
	}
	maxValue := bytes.Repeat([]byte{7}, maxValueBytes)
	if err := store.Set(ctx, "scope", "name", maxValue); err != nil {
		t.Fatal(err)
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		t.Fatal(err)
	}
	var leaked atomic.Bool
	dsn := (&url.URL{Scheme: "file", Path: absolute}).String()
	checked := sql.OpenDB(checkingConnector{dsn: dsn, leaked: &leaked})
	defer checked.Close()
	reader, err := Open(ctx, checked, key)
	if err != nil {
		t.Fatal(err)
	}
	got, err := reader.Get(ctx, "scope", "name")
	if err != nil || !bytes.Equal(got, maxValue) {
		t.Fatalf("maximum-sized value: %v", err)
	}
	if _, err := db.Exec(`PRAGMA ignore_check_constraints = ON`); err != nil {
		t.Fatal(err)
	}
	for _, expression := range []string{
		"zeroblob(1048605)", "zeroblob(4194304)", "CAST(zeroblob(4194304) AS TEXT)", "42",
	} {
		if _, err := db.Exec(`UPDATE secrets_values SET value = ` + expression); err != nil {
			t.Fatal(err)
		}
		if _, err := reader.Get(ctx, "scope", "name"); !errors.Is(err, ErrInvalid) {
			t.Fatalf("invalid value %s: %v", expression, err)
		}
	}
	for _, expression := range []string{
		"zeroblob(4194304)", "CAST(zeroblob(4194304) AS TEXT)", "42",
	} {
		if _, err := db.Exec(`UPDATE secrets_metadata SET key_check = ` + expression); err != nil {
			t.Fatal(err)
		}
		if _, err := Open(ctx, checked, key); !errors.Is(err, ErrAuthentication) {
			t.Fatalf("invalid key check %s: %v", expression, err)
		}
	}
	if _, err := db.Exec(`UPDATE secrets_metadata SET version = zeroblob(4194304)`); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(ctx, checked, key); !errors.Is(err, ErrInvalid) {
		t.Fatalf("invalid version: %v", err)
	}
	if leaked.Load() {
		t.Fatal("SQLite returned an oversized value to Go")
	}
}

// TestKeyProtection checks permissions, links, missing keys and wrong keys on reopen.
func TestKeyProtection(t *testing.T) {
	ctx := context.Background()
	path, key := fixture(t)
	db := database(t, path)
	if _, err := Initialize(ctx, db, key); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(key)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("key mode: %v, %v", info, err)
	}
	if err := os.Chmod(key, 0640); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(ctx, db, key); err == nil {
		t.Fatal("accepted permissive key")
	}
	if err := os.Chmod(key, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Dir(key), 0750); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(ctx, db, key); err == nil {
		t.Fatal("accepted permissive directory")
	}
	if err := os.Chmod(filepath.Dir(key), 0700); err != nil {
		t.Fatal(err)
	}
	dirLink := filepath.Join(filepath.Dir(filepath.Dir(key)), "key-directory-link")
	if err := os.Symlink("keys", dirLink); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(ctx, db, filepath.Join(dirLink, "key")); err == nil {
		t.Fatal("accepted symlinked key directory")
	}
	linked := filepath.Join(filepath.Dir(key), "linked")
	if err := os.Symlink("key", linked); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(ctx, db, linked); err == nil {
		t.Fatal("accepted symlink")
	}
	if err := os.Remove(linked); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(key, linked); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(ctx, db, key); err == nil {
		t.Fatal("accepted hard-linked key")
	}
	if err := os.Remove(linked); err != nil {
		t.Fatal(err)
	}
	original, err := os.ReadFile(key)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(key, bytes.Repeat([]byte{1}, keySize), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(ctx, db, key); !errors.Is(err, ErrAuthentication) {
		t.Fatalf("wrong key: %v", err)
	}
	if err := os.WriteFile(key, original[:1], 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(ctx, db, key); err == nil {
		t.Fatal("accepted truncated key")
	}
	if err := os.Remove(key); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(ctx, db, key); err == nil {
		t.Fatal("accepted missing key")
	}
	if _, err := Initialize(ctx, db, key); !errors.Is(err, ErrInitialized) {
		t.Fatalf("reinitialized missing key: %v", err)
	}
	if _, err := os.Stat(key); !os.IsNotExist(err) {
		t.Fatalf("missing key was recreated: %v", err)
	}
}

// TestConcurrentInitialize ensures competing creators cannot replace a key.
func TestConcurrentInitialize(t *testing.T) {
	ctx := context.Background()
	path, key := fixture(t)
	const workers = 12
	start := make(chan struct{})
	results := make(chan error, workers)
	var wg sync.WaitGroup
	for range workers {
		db := database(t, path)
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, err := Initialize(ctx, db, key)
			results <- err
		}()
	}
	close(start)
	wg.Wait()
	close(results)
	successes := 0
	for err := range results {
		if err == nil {
			successes++
		}
	}
	if successes != 1 {
		t.Fatalf("initialization successes = %d, want 1", successes)
	}
	db := database(t, path)
	if _, err := Open(ctx, db, key); err != nil {
		t.Fatalf("open winning initialization: %v", err)
	}
}

// TestConcurrentDifferentKeys verifies one database cannot be initialized with two keys.
func TestConcurrentDifferentKeys(t *testing.T) {
	ctx := context.Background()
	path, key := fixture(t)
	keys := []string{key, key + "-other"}
	start := make(chan struct{})
	results := make(chan error, len(keys))
	var wg sync.WaitGroup
	for _, keyPath := range keys {
		db := database(t, path)
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, err := Initialize(ctx, db, keyPath)
			results <- err
		}()
	}
	close(start)
	wg.Wait()
	close(results)
	successes := 0
	for err := range results {
		if err == nil {
			successes++
		}
	}
	if successes != 1 {
		t.Fatalf("initialization successes = %d, want 1", successes)
	}
	db := database(t, path)
	openCount := 0
	for _, keyPath := range keys {
		if _, err := Open(ctx, db, keyPath); err == nil {
			openCount++
		}
	}
	if openCount != 1 {
		t.Fatalf("usable keys = %d, want 1", openCount)
	}
}

// TestInputAndFailures verifies invalid inputs and initialization failures are reported.
func TestInputAndFailures(t *testing.T) {
	ctx := context.Background()
	path, key := fixture(t)
	db := database(t, path)
	if _, err := Initialize(ctx, db, ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("empty key path: %v", err)
	}
	if err := os.WriteFile(key, []byte("partial"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Initialize(ctx, db, key); err == nil {
		t.Fatal("overwrote partial key")
	}
	if err := os.Remove(key); err != nil {
		t.Fatal(err)
	}
	store, err := Initialize(ctx, db, key)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		scope, name string
		value       []byte
	}{
		{"", "name", nil}, {" scope", "name", nil}, {"scope", "x\x00y", nil},
		{"scope", "name", make([]byte, maxValueBytes+1)},
	} {
		if err := store.Set(ctx, tc.scope, tc.name, tc.value); !errors.Is(err, ErrInvalid) {
			t.Fatalf("invalid input accepted: %v", err)
		}

	}
	if err := store.Set(ctx, "scope", "name", nil); err != nil {
		t.Fatal(err)
	}
	if got, err := store.Get(ctx, "scope", "name"); err != nil || len(got) != 0 {
		t.Fatalf("empty value = %v, %v", got, err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := store.Set(ctx, "scope", "name", nil); err == nil {
		t.Fatal("ignored database failure")
	}
}

// TestInitializationFailureLeavesKey checks that schema failures never silently replace a key.
func TestInitializationFailureLeavesKey(t *testing.T) {
	ctx := context.Background()
	path, key := fixture(t)
	db := database(t, path)
	if _, err := db.Exec(`CREATE TABLE unrelated (id INTEGER)`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		t.Fatal(err)
	}
	readonly, err := sql.Open("sqlite", (&url.URL{Scheme: "file", Path: absolute}).String()+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer readonly.Close()
	if _, err := Initialize(ctx, readonly, key); err == nil {
		t.Fatal("initialized read-only database")
	}
	before, err := os.ReadFile(key)
	if err != nil || len(before) != keySize {
		t.Fatalf("missing key after failure: %v", err)
	}
	db = database(t, path)
	if _, err := Initialize(ctx, db, key); err == nil {
		t.Fatal("replaced existing key after failed initialization")
	}
	after, err := os.ReadFile(key)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("key changed after failure: %v", err)
	}
	if _, err := Open(ctx, db, key); err == nil {
		t.Fatal("opened without an initialized schema")
	}
}
