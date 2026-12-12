// These tests cover administrator setup and the server-side session lifecycle.
package auth

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"falco/internal/storage"

	_ "modernc.org/sqlite"
)

var databaseNumber atomic.Uint64

// testStore makes an isolated in-memory SQLite database for each test.
func testStore(t *testing.T) (*Store, *sql.DB) {
	t.Helper()
	name := databaseNumber.Add(1)
	db, err := sql.Open("sqlite", fmt.Sprintf("file:auth-test-%d?mode=memory&cache=shared&_pragma=busy_timeout(5000)", name))
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	if err := InitSchema(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	return New(db), db
}

// TestLegacyAuthenticationMigration retains usable credentials and sessions.
func TestLegacyAuthenticationMigration(t *testing.T) {
	ctx := context.Background()
	name := testDatabaseFile(t)
	db := openTestDatabase(t, name)
	if _, err := db.Exec(`CREATE TABLE auth_admin (
		id INTEGER PRIMARY KEY CHECK(id = 1),
		password_hash TEXT NOT NULL CHECK(typeof(password_hash) = 'text'));
		CREATE TABLE auth_sessions (
		token_digest BLOB PRIMARY KEY NOT NULL CHECK(typeof(token_digest) = 'blob' AND length(token_digest) = 32),
		expires_at INTEGER NOT NULL CHECK(typeof(expires_at) = 'integer'));`); err != nil {
		t.Fatal(err)
	}
	old := New(db)
	if err := old.Setup(ctx, "a longer password"); err != nil {
		t.Fatal(err)
	}
	token, err := old.Login(ctx, "a longer password")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	migrated, err := storage.Open(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	defer migrated.Close()
	store := New(migrated)
	if err := store.CheckSession(ctx, token); err != nil {
		t.Fatalf("legacy session: %v", err)
	}
	if _, err := store.Login(ctx, "a longer password"); err != nil {
		t.Fatalf("legacy credentials: %v", err)
	}
}

// testDatabaseFile reserves an isolated SQLite file and removes it after the test.
func testDatabaseFile(t *testing.T) string {
	t.Helper()
	name := fmt.Sprintf("auth-test-%d-%d.db", os.Getpid(), databaseNumber.Add(1))
	file, err := os.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Remove(name); err != nil {
			t.Errorf("remove test database: %v", err)
		}
	})
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	return name
}

// openTestDatabase opens a separate SQLite connection pool to the test file.
func openTestDatabase(t *testing.T, name string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+name+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	if err := db.PingContext(context.Background()); err != nil {
		t.Fatal(err)
	}
	return db
}

// TestSetupAndSessions exercises verification, digest storage, expiry and revocation.
func TestSetupAndSessions(t *testing.T) {
	ctx := context.Background()
	store, db := testStore(t)
	now := time.Unix(1_700_000_000, 0)
	store.now = func() time.Time { return now }

	if _, err := store.Login(ctx, "password"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("login before setup: %v", err)
	}
	if err := store.Setup(ctx, "a longer password"); err != nil {
		t.Fatal(err)
	}
	if err := store.Setup(ctx, "replacement password"); !errors.Is(err, ErrAlreadySetup) {
		t.Fatalf("second setup: %v", err)
	}
	if _, err := store.Login(ctx, "wrong"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("wrong password: %v", err)
	}
	token, err := store.Login(ctx, "a longer password")
	if err != nil {
		t.Fatal(err)
	}
	other, err := store.Login(ctx, "a longer password")
	if err != nil || other == token {
		t.Fatalf("second session: distinct=%t err=%v", other != token, err)
	}
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil || len(raw) != tokenSize {
		t.Fatal("invalid issued token")
	}
	digest := sha256.Sum256(raw)
	var stored []byte
	var expiry int64
	if err := db.QueryRowContext(ctx, `SELECT token_digest, expires_at FROM auth_sessions WHERE token_digest = ?`, digest[:]).Scan(&stored, &expiry); err != nil {
		t.Fatal(err)
	}
	if string(stored) != string(digest[:]) || expiry != now.Add(sessionLife).Unix() {
		t.Fatal("incorrect session record")
	}
	if err := store.CheckSession(ctx, token); err != nil {
		t.Fatalf("valid session: %v", err)
	}
	if err := store.RevokeSession(ctx, token); err != nil {
		t.Fatal(err)
	}
	if err := store.CheckSession(ctx, token); !errors.Is(err, ErrInvalidSession) {
		t.Fatalf("revoked session: %v", err)
	}
	now = now.Add(sessionLife)
	if err := store.CheckSession(ctx, other); !errors.Is(err, ErrInvalidSession) {
		t.Fatalf("session at expiry: %v", err)
	}
}

// TestSessionPersistence verifies sessions across database reopen, revocation and expiry.
func TestSessionPersistence(t *testing.T) {
	ctx := context.Background()
	name := testDatabaseFile(t)
	db := openTestDatabase(t, name)
	if err := InitSchema(ctx, db); err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1_700_000_000, 0)
	store := New(db)
	store.now = func() time.Time { return now }
	if err := store.Setup(ctx, "a longer password"); err != nil {
		t.Fatal(err)
	}
	revoked, err := store.Login(ctx, "a longer password")
	if err != nil {
		t.Fatal(err)
	}
	expiring, err := store.Login(ctx, "a longer password")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	db = openTestDatabase(t, name)
	store = New(db)
	store.now = func() time.Time { return now }
	for _, token := range []string{revoked, expiring} {
		if err := store.CheckSession(ctx, token); err != nil {
			t.Fatalf("session lost after reopen: %v", err)
		}
	}
	if err := store.RevokeSession(ctx, revoked); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	db = openTestDatabase(t, name)
	store = New(db)
	store.now = func() time.Time { return now }
	if err := store.CheckSession(ctx, revoked); !errors.Is(err, ErrInvalidSession) {
		t.Fatalf("revocation lost after reopen: %v", err)
	}
	if err := store.CheckSession(ctx, expiring); err != nil {
		t.Fatalf("unrevoked session lost after reopen: %v", err)
	}
	now = now.Add(sessionLife)
	if err := store.CheckSession(ctx, expiring); !errors.Is(err, ErrInvalidSession) {
		t.Fatalf("persisted session accepted at expiry: %v", err)
	}
}

// TestSetupPasswordPolicy checks character and byte boundaries without imposing composition rules.
func TestSetupPasswordPolicy(t *testing.T) {
	ctx := context.Background()
	store, _ := testStore(t)
	for _, password := range []string{
		"", strings.Repeat("x", 14), strings.Repeat("é", 14),
		strings.Repeat("x", 15) + "\xff", strings.Repeat("x", passwordLimit+1),
	} {
		if err := store.Setup(ctx, password); !errors.Is(err, ErrInvalidPassword) {
			t.Fatalf("invalid setup password accepted: %v", err)
		}
	}
	for _, password := range []string{
		strings.Repeat("x", 15), strings.Repeat("é", 15),
		strings.Repeat("🙂", 64), strings.Repeat("x", passwordLimit),
		strings.Repeat("🙂", 256),
	} {
		store, _ := testStore(t)
		if err := store.Setup(ctx, password); err != nil {
			t.Fatalf("valid setup password rejected: %v", err)
		}
		if _, err := store.Login(ctx, password); err != nil {
			t.Fatalf("valid password could not log in: %v", err)
		}
	}
}

// TestConcurrentSetup checks independent connections cannot create two administrators.
func TestConcurrentSetup(t *testing.T) {
	ctx := context.Background()
	name := testDatabaseFile(t)
	db := openTestDatabase(t, name)
	if err := InitSchema(ctx, db); err != nil {
		t.Fatal(err)
	}
	stores := []*Store{New(db), New(openTestDatabase(t, name))}
	passwords := []string{"first candidate", "second candidate"}
	results := make([]error, len(passwords))
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range passwords {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			results[i] = stores[i].Setup(ctx, passwords[i])
		}(i)
	}
	close(start)
	wg.Wait()
	winner := -1
	for i, err := range results {
		if err == nil {
			if winner != -1 {
				t.Fatal("multiple setup winners")
			}
			winner = i
		} else if !errors.Is(err, ErrAlreadySetup) {
			t.Fatalf("setup contender: %v", err)
		}
	}
	if winner < 0 {
		t.Fatal("no setup winner")
	}
	var count int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM auth_admin`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("admin count %d: %v", count, err)
	}
	if _, err := stores[0].Login(ctx, passwords[winner]); err != nil {
		t.Fatalf("winner cannot log in: %v", err)
	}
	if _, err := stores[0].Login(ctx, passwords[1-winner]); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("loser can log in: %v", err)
	}
}

// TestMalformedData checks that invalid credentials and stored hashes fail closed.
func TestMalformedData(t *testing.T) {
	ctx := context.Background()
	store, db := testStore(t)
	for _, password := range []string{"", strings.Repeat("x", passwordLimit+1)} {
		if err := store.Setup(ctx, password); !errors.Is(err, ErrInvalidPassword) {
			t.Fatalf("invalid setup password: %v", err)
		}
		if _, err := store.Login(ctx, password); !errors.Is(err, ErrInvalidCredentials) {
			t.Fatalf("invalid login password: %v", err)
		}
	}
	for _, token := range []string{"", strings.Repeat("A", 43) + "=", strings.Repeat("!", 43), strings.Repeat("A", 42) + "B"} {
		if err := store.CheckSession(ctx, token); !errors.Is(err, ErrInvalidSession) {
			t.Fatalf("invalid token accepted: %v", err)
		}
		if err := store.RevokeSession(ctx, token); !errors.Is(err, ErrInvalidSession) {
			t.Fatalf("invalid revocation accepted: %v", err)
		}
	}
	hashes := []string{
		"", "$argon2id$v=19$m=4294967295,t=3,p=4$a$b",
		passwordPrefix + strings.Repeat("A", 22) + "$" + strings.Repeat("A", 42) + "B",
		passwordPrefix + strings.Repeat("A", 21) + "!$" + strings.Repeat("A", 43),
	}
	for _, hash := range hashes {
		if _, err := db.ExecContext(ctx, `INSERT OR REPLACE INTO auth_admin (id, password_hash) VALUES (1, ?)`, hash); err != nil {
			t.Fatal(err)
		}
		if _, err := store.Login(ctx, "password"); !errors.Is(err, ErrCorruptData) {
			t.Fatalf("malformed hash accepted: %v", err)
		}
	}
	token := base64.RawURLEncoding.EncodeToString(make([]byte, tokenSize))
	digest := sha256.Sum256(make([]byte, tokenSize))
	if _, err := db.ExecContext(ctx, `PRAGMA ignore_check_constraints = ON`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO auth_sessions (token_digest, expires_at) VALUES (?, 'invalid')`, digest[:]); err != nil {
		t.Fatal(err)
	}
	if err := store.CheckSession(ctx, token); err == nil {
		t.Fatal("malformed expiry accepted")
	}
}

// TestSchemaAndDatabaseErrors checks explicit initialization and error propagation.
func TestSchemaAndDatabaseErrors(t *testing.T) {
	ctx := context.Background()
	store, db := testStore(t)
	var before int
	if err := db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if err := InitSchema(ctx, db); err != nil {
		t.Fatalf("repeat schema initialization: %v", err)
	}
	var version int
	if err := db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil || version != before {
		t.Fatalf("schema changed migration version: %d %v", version, err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := store.Setup(ctx, "a longer password"); err == nil {
		t.Fatal("setup succeeded on closed database")
	}
	if _, err := store.Login(ctx, "password"); err == nil {
		t.Fatal("login succeeded on closed database")
	}
	if err := store.CheckSession(ctx, strings.Repeat("A", 43)); err == nil {
		t.Fatal("session check succeeded on closed database")
	}
}
