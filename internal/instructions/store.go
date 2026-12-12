// Package instructions stores editable agent text as data, separate from policy.
package instructions

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

const (
	// MaxPersonalityBytes bounds the saved personality text in bytes.
	MaxPersonalityBytes = 16384
	// MaxGeneralInstructionsBytes bounds the saved general-instruction text in bytes.
	MaxGeneralInstructionsBytes = 16384
)

// ErrInvalid means instruction text is invalid or exceeds its byte limit.
var ErrInvalid = errors.New("invalid instructions")

// Settings keeps the two independently editable text fields separate.
type Settings struct {
	Personality         string
	GeneralInstructions string
}

// Store edits user-provided text in a caller-owned, migrated database.
type Store struct {
	db *sql.DB
}

// New uses a caller-owned database initialized by shared storage migrations.
func New(db *sql.DB) *Store {
	return &Store{db: db}
}

// Get returns saved text, or empty fields when no values have been saved.
func (s *Store) Get(ctx context.Context) (Settings, error) {
	var settings Settings
	err := s.db.QueryRowContext(ctx, `SELECT personality, general_instructions
		FROM agent_instructions WHERE id = 1`).
		Scan(&settings.Personality, &settings.GeneralInstructions)
	if errors.Is(err, sql.ErrNoRows) {
		return Settings{}, nil
	}
	if err != nil {
		return Settings{}, fmt.Errorf("read instructions: %w", err)
	}
	return settings, nil
}

// SetPersonality saves only personality text so independent edits do not clobber instructions.
func (s *Store) SetPersonality(ctx context.Context, text string) error {
	if !validText(text, MaxPersonalityBytes) {
		return fmt.Errorf("%w: personality", ErrInvalid)
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO agent_instructions
		(id, personality, general_instructions) VALUES (1, ?, '')
		ON CONFLICT(id) DO UPDATE SET personality = excluded.personality`, text)
	if err != nil {
		return fmt.Errorf("write personality: %w", err)
	}
	return nil
}

// SetGeneralInstructions saves only general instructions, preserving concurrent personality edits.
func (s *Store) SetGeneralInstructions(ctx context.Context, text string) error {
	if !validText(text, MaxGeneralInstructionsBytes) {
		return fmt.Errorf("%w: general instructions", ErrInvalid)
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO agent_instructions
		(id, personality, general_instructions) VALUES (1, '', ?)
		ON CONFLICT(id) DO UPDATE SET general_instructions = excluded.general_instructions`, text)
	if err != nil {
		return fmt.Errorf("write general instructions: %w", err)
	}
	return nil
}

// validText checks UTF-8, NUL and byte-length constraints without truncation.
func validText(text string, max int) bool {
	return utf8.ValidString(text) && len(text) <= max && !strings.ContainsRune(text, '\x00')
}
