// Package auth provides the local administrator's password and session store.
package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"
)

var (
	ErrAlreadySetup       = errors.New("administrator already exists")
	ErrInvalidPassword    = errors.New("password must be valid UTF-8, at least 15 characters, and at most 1024 bytes")
	ErrInvalidCredentials = errors.New("invalid credentials")
	ErrInvalidSession     = errors.New("invalid or expired session")
	ErrCorruptData        = errors.New("invalid stored authentication data")
)

const (
	passwordPrefix = "$argon2id$v=19$m=65536,t=3,p=4$"
	passwordLimit  = 1024
	saltSize       = 16
	keySize        = 32
	tokenSize      = 32
	sessionLife    = 24 * time.Hour
)

// Store uses the caller's SQLite database without owning its lifecycle.
type Store struct {
	db  *sql.DB
	now func() time.Time
}

// New creates a store; the caller must explicitly initialize the schema first.
func New(db *sql.DB) *Store {
	return &Store{db: db, now: time.Now}
}

// InitSchema creates the standalone tables atomically without changing the
// shared database's migration version.
func InitSchema(ctx context.Context, db *sql.DB) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin auth schema: %w", err)
	}
	defer tx.Rollback()
	for _, statement := range []string{
		`CREATE TABLE IF NOT EXISTS auth_admin (
			id INTEGER PRIMARY KEY CHECK(id = 1),
			password_hash TEXT NOT NULL CHECK(typeof(password_hash) = 'text')
		)`,
		`CREATE TABLE IF NOT EXISTS auth_sessions (
			token_digest BLOB PRIMARY KEY NOT NULL CHECK(typeof(token_digest) = 'blob' AND length(token_digest) = 32),
			expires_at INTEGER NOT NULL CHECK(typeof(expires_at) = 'integer')
		)`,
	} {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("create auth schema: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit auth schema: %w", err)
	}
	return nil
}

// Setup atomically creates the sole administrator and never replaces one.
func (s *Store) Setup(ctx context.Context, password string) error {
	if !validSetupPassword(password) {
		return ErrInvalidPassword
	}
	salt := make([]byte, saltSize)
	if _, err := rand.Read(salt); err != nil {
		return fmt.Errorf("generate password salt: %w", err)
	}
	hash := encodePassword(password, salt)
	result, err := s.db.ExecContext(ctx, `INSERT INTO auth_admin (id, password_hash) VALUES (1, ?) ON CONFLICT(id) DO NOTHING`, hash)
	if err != nil {
		return fmt.Errorf("create administrator: %w", err)
	}
	n, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("check administrator creation: %w", err)
	}
	if n != 1 {
		return ErrAlreadySetup
	}
	return nil
}

// Login verifies the password and returns a new random bearer token.
func (s *Store) Login(ctx context.Context, password string) (string, error) {
	if !validPassword(password) {
		return "", ErrInvalidCredentials
	}
	var hash, hashType string
	err := s.db.QueryRowContext(ctx, `SELECT password_hash, typeof(password_hash) FROM auth_admin WHERE id = 1`).Scan(&hash, &hashType)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrInvalidCredentials
	}
	if err != nil {
		return "", fmt.Errorf("read administrator: %w", err)
	}
	if hashType != "text" {
		return "", ErrCorruptData
	}
	ok, err := verifyPassword(password, hash)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", ErrInvalidCredentials
	}
	raw := make([]byte, tokenSize)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("generate session token: %w", err)
	}
	digest := sha256.Sum256(raw)
	expires := s.now().Add(sessionLife).Unix()
	// Recheck the hash during insertion so a replaced account cannot get an old login.
	result, err := s.db.ExecContext(ctx, `INSERT INTO auth_sessions (token_digest, expires_at)
		SELECT ?, ? FROM auth_admin WHERE id = 1 AND password_hash = ?`, digest[:], expires, hash)
	if err != nil {
		return "", fmt.Errorf("create session: %w", err)
	}
	n, err := result.RowsAffected()
	if err != nil {
		return "", fmt.Errorf("check session creation: %w", err)
	}
	if n != 1 {
		return "", ErrInvalidCredentials
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

// CheckSession accepts only a well-formed, unexpired token present in the store.
func (s *Store) CheckSession(ctx context.Context, token string) error {
	digest, ok := tokenDigest(token)
	if !ok {
		return ErrInvalidSession
	}
	var expires int64
	var expiryType string
	err := s.db.QueryRowContext(ctx, `SELECT expires_at, typeof(expires_at) FROM auth_sessions WHERE token_digest = ?`, digest[:]).Scan(&expires, &expiryType)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrInvalidSession
	}
	if err != nil {
		return fmt.Errorf("read session: %w", err)
	}
	if expiryType != "integer" {
		return ErrCorruptData
	}
	if expires <= s.now().Unix() {
		return ErrInvalidSession
	}
	return nil
}

// RevokeSession removes a token so it can no longer authenticate.
func (s *Store) RevokeSession(ctx context.Context, token string) error {
	digest, ok := tokenDigest(token)
	if !ok {
		return ErrInvalidSession
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM auth_sessions WHERE token_digest = ?`, digest[:]); err != nil {
		return fmt.Errorf("revoke session: %w", err)
	}
	return nil
}

// validSetupPassword applies the single-factor minimum when setting a password.
func validSetupPassword(password string) bool {
	return validPassword(password) && utf8.ValidString(password) && utf8.RuneCountInString(password) >= 15
}

// validPassword bounds input before password verification.
func validPassword(password string) bool {
	return len(password) > 0 && len(password) <= passwordLimit
}

// encodePassword records a random salt and fixed RFC 9106 Argon2id parameters.
func encodePassword(password string, salt []byte) string {
	key := argon2.IDKey([]byte(password), salt, 3, 64*1024, 4, keySize)
	return passwordPrefix + base64.RawStdEncoding.EncodeToString(salt) + "$" + base64.RawStdEncoding.EncodeToString(key)
}

// verifyPassword rejects unexpected encodings before doing bounded Argon2 work.
func verifyPassword(password, encoded string) (bool, error) {
	expectedLength := len(passwordPrefix) + base64.RawStdEncoding.EncodedLen(saltSize) + 1 + base64.RawStdEncoding.EncodedLen(keySize)
	if len(encoded) != expectedLength || !strings.HasPrefix(encoded, passwordPrefix) {
		return false, ErrCorruptData
	}
	parts := strings.Split(strings.TrimPrefix(encoded, passwordPrefix), "$")
	if len(parts) != 2 || len(parts[0]) != base64.RawStdEncoding.EncodedLen(saltSize) || len(parts[1]) != base64.RawStdEncoding.EncodedLen(keySize) {
		return false, ErrCorruptData
	}
	salt, err := base64.RawStdEncoding.Strict().DecodeString(parts[0])
	if err != nil || len(salt) != saltSize {
		return false, ErrCorruptData
	}
	expected, err := base64.RawStdEncoding.Strict().DecodeString(parts[1])
	if err != nil || len(expected) != keySize {
		return false, ErrCorruptData
	}
	actual := argon2.IDKey([]byte(password), salt, 3, 64*1024, 4, keySize)
	return subtle.ConstantTimeCompare(actual, expected) == 1, nil
}

// tokenDigest rejects noncanonical tokens before deriving their database key.
func tokenDigest(token string) ([sha256.Size]byte, bool) {
	var zero [sha256.Size]byte
	if len(token) != base64.RawURLEncoding.EncodedLen(tokenSize) {
		return zero, false
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(token)
	if err != nil || len(raw) != tokenSize {
		return zero, false
	}
	return sha256.Sum256(raw), true
}
