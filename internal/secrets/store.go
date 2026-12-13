// Package secrets stores encrypted, scoped secret values in SQLite.
package secrets

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

const (
	keySize       = 32
	maxNameBytes  = 256
	maxValueBytes = 1 << 20
)

var (
	// ErrNotFound indicates that the requested scoped secret does not exist.
	ErrNotFound = errors.New("secret not found")
	// ErrInvalid indicates invalid input or an invalid encrypted record.
	ErrInvalid = errors.New("invalid secret data")
	// ErrAuthentication indicates that a key or encrypted record failed authentication.
	ErrAuthentication = errors.New("secret authentication failed")
	// ErrInitialized indicates that a secrets schema already exists.
	ErrInitialized = errors.New("secrets schema already exists")
	// ErrUnsupportedPlatform indicates that secure key handling is unavailable.
	ErrUnsupportedPlatform = errors.New("secret key storage is unsupported on this platform")
)

// Store uses the caller's SQLite connection and keeps its encryption key in memory.
type Store struct {
	db   queryer
	aead cipher.AEAD
}

// queryer is the part of *sql.DB and *sql.Tx that the store needs.
type queryer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// WithTx returns a view of the store whose reads and writes run inside tx,
// so secret changes can commit or roll back together with related rows.
func (s *Store) WithTx(tx *sql.Tx) *Store {
	return &Store{db: tx, aead: s.aead}
}

// Initialize creates a new key and standalone schema; it never replaces either.
// An interrupted or failed initialization may leave a key requiring manual recovery.
func Initialize(ctx context.Context, db *sql.DB, keyPath string) (*Store, error) {
	if db == nil {
		return nil, fmt.Errorf("%w: nil database", ErrInvalid)
	}
	if err := checkPlatform(); err != nil {
		return nil, err
	}
	if err := schemaAbsent(ctx, db); err != nil {
		return nil, err
	}
	key, err := createKey(keyPath)
	if err != nil {
		return nil, err
	}
	aead, err := newAEAD(key)
	clear(key)
	if err != nil {
		return nil, err
	}
	check, err := seal(aead, []byte("falco secrets key check"), []byte("falco/secrets/key-check/v1"))
	if err != nil {
		return nil, err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin secrets initialization: %w", err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `CREATE TABLE secrets_metadata (
		id INTEGER PRIMARY KEY CHECK(id = 1),
		version INTEGER NOT NULL CHECK(version = 1),
		key_check BLOB NOT NULL CHECK(typeof(key_check) = 'blob')
	);
	CREATE TABLE secrets_values (
		scope TEXT NOT NULL CHECK(typeof(scope) = 'text'),
		name TEXT NOT NULL CHECK(typeof(name) = 'text'),
		value BLOB NOT NULL CHECK(typeof(value) = 'blob'),
		PRIMARY KEY(scope, name)
	);`); err != nil {
		return nil, fmt.Errorf("create secrets schema: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO secrets_metadata(id, version, key_check) VALUES(1, 1, ?)`, check); err != nil {
		return nil, fmt.Errorf("write secrets key check: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit secrets initialization: %w", err)
	}
	return &Store{db: db, aead: aead}, nil
}

// Open verifies the existing key against the database and never creates a key.
func Open(ctx context.Context, db *sql.DB, keyPath string) (*Store, error) {
	if db == nil {
		return nil, fmt.Errorf("%w: nil database", ErrInvalid)
	}
	if err := checkPlatform(); err != nil {
		return nil, err
	}
	key, err := readKey(keyPath)
	if err != nil {
		return nil, err
	}
	aead, err := newAEAD(key)
	clear(key)
	if err != nil {
		return nil, err
	}
	var version sql.NullInt64
	var check []byte
	// SQLite returns only a correctly sized blob, rather than copying corrupt data to Go.
	if err := db.QueryRowContext(ctx, `SELECT
		CASE WHEN typeof(version) = 'integer' THEN version END,
		CASE WHEN typeof(key_check) = 'blob' THEN
			CASE WHEN length(key_check) = ? THEN key_check END
		END FROM secrets_metadata WHERE id = 1`,
		len("falco secrets key check")+aead.NonceSize()+aead.Overhead()).Scan(&version, &check); err != nil {
		return nil, fmt.Errorf("read secrets metadata: %w", err)
	}
	if !version.Valid {
		return nil, fmt.Errorf("%w: secrets schema version", ErrInvalid)
	}
	if version.Int64 != 1 {
		return nil, fmt.Errorf("unsupported secrets schema version %d", version.Int64)
	}
	plain, err := unseal(aead, check, []byte("falco/secrets/key-check/v1"))
	if err != nil || string(plain) != "falco secrets key check" {
		return nil, ErrAuthentication
	}
	return &Store{db: db, aead: aead}, nil
}

// schemaAbsent refuses reinitialization even if the original key is missing.
func schemaAbsent(ctx context.Context, db *sql.DB) error {
	var count int
	err := db.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master
		WHERE name IN ('secrets_metadata', 'secrets_values')`).Scan(&count)
	if err != nil {
		return fmt.Errorf("check secrets schema: %w", err)
	}
	if count != 0 {
		return ErrInitialized
	}
	return nil
}

// Set creates or replaces one value, which also supports credential rotation.
func (s *Store) Set(ctx context.Context, scope, name string, value []byte) error {
	if !validName(scope) || !validName(name) || len(value) > maxValueBytes {
		return ErrInvalid
	}
	encrypted, err := seal(s.aead, value, identity(scope, name))
	if err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO secrets_values(scope, name, value) VALUES(?, ?, ?)
		ON CONFLICT(scope, name) DO UPDATE SET value = excluded.value`, scope, name, encrypted); err != nil {
		return fmt.Errorf("store secret: %w", err)
	}
	return nil
}

// Get decrypts a value for trusted application code, not for direct UI exposure.
func (s *Store) Get(ctx context.Context, scope, name string) ([]byte, error) {
	if !validName(scope) || !validName(name) {
		return nil, ErrInvalid
	}
	var encrypted []byte
	// The CASE limits the value returned by SQLite in the same read as the lookup.
	err := s.db.QueryRowContext(ctx, `SELECT CASE WHEN typeof(value) = 'blob' THEN
		CASE WHEN length(value) <= ? THEN value END
		END FROM secrets_values WHERE scope = ? AND name = ?`,
		maxValueBytes+s.aead.NonceSize()+s.aead.Overhead(), scope, name).Scan(&encrypted)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("read secret: %w", err)
	}
	if encrypted == nil {
		return nil, ErrInvalid
	}
	return unseal(s.aead, encrypted, identity(scope, name))
}

// Delete removes a value and reports whether it was present.
func (s *Store) Delete(ctx context.Context, scope, name string) error {
	if !validName(scope) || !validName(name) {
		return ErrInvalid
	}
	result, err := s.db.ExecContext(ctx, `DELETE FROM secrets_values WHERE scope = ? AND name = ?`, scope, name)
	if err != nil {
		return fmt.Errorf("delete secret: %w", err)
	}
	n, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("check secret deletion: %w", err)
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// validName bounds identifiers and rejects whitespace ambiguity and invalid text.
func validName(s string) bool {
	return len(s) > 0 && len(s) <= maxNameBytes && utf8.ValidString(s) &&
		s == strings.TrimSpace(s) && !strings.ContainsRune(s, 0)
}

// identity binds the format, scope and name without ambiguous concatenation.
func identity(scope, name string) []byte {
	out := []byte("falco/secrets/value/v1")
	out = binary.BigEndian.AppendUint32(out, uint32(len(scope)))
	out = append(out, scope...)
	out = binary.BigEndian.AppendUint32(out, uint32(len(name)))
	return append(out, name...)
}

// newAEAD constructs AES-256-GCM using the separately stored random key.
func newAEAD(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("initialize secret cipher: %w", err)
	}
	return cipher.NewGCM(block)
}

// seal prefixes a fresh random nonce to authenticated ciphertext.
func seal(aead cipher.AEAD, plain, aad []byte) ([]byte, error) {
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, fmt.Errorf("generate secret nonce: %w", err)
	}
	return aead.Seal(nonce, nonce, plain, aad), nil
}

// unseal rejects truncated and modified ciphertext without returning plaintext.
func unseal(aead cipher.AEAD, value, aad []byte) ([]byte, error) {
	if len(value) < aead.NonceSize()+aead.Overhead() {
		return nil, ErrAuthentication
	}
	plain, err := aead.Open(nil, value[:aead.NonceSize()], value[aead.NonceSize():], aad)
	if err != nil {
		return nil, ErrAuthentication
	}
	return plain, nil
}
