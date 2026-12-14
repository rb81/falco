// Package instructions stores editable agent text as data, separate from policy.
package instructions

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"falco/internal/nowctx"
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

// MaxNameBytes and MaxDescriptionBytes bound the agent profile text.
const (
	MaxNameBytes        = 80
	MaxDescriptionBytes = 500
)

// Profile is the agent's display name and short description.
type Profile struct {
	Name        string
	Description string
}

// GetProfile returns the saved agent profile, or empty fields when unset.
func (s *Store) GetProfile(ctx context.Context) (Profile, error) {
	var p Profile
	err := s.db.QueryRowContext(ctx, `SELECT name, description FROM agent_profile WHERE id = 1`).Scan(&p.Name, &p.Description)
	if errors.Is(err, sql.ErrNoRows) {
		return Profile{}, nil
	}
	if err != nil {
		return Profile{}, fmt.Errorf("read profile: %w", err)
	}
	return p, nil
}

// SetProfile saves the agent name and description together.
func (s *Store) SetProfile(ctx context.Context, p Profile) error {
	if !validText(p.Name, MaxNameBytes) || !validText(p.Description, MaxDescriptionBytes) {
		return fmt.Errorf("%w: profile", ErrInvalid)
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO agent_profile (id, name, description) VALUES (1, ?, ?)
		ON CONFLICT(id) DO UPDATE SET name = excluded.name, description = excluded.description`, p.Name, p.Description)
	if err != nil {
		return fmt.Errorf("write profile: %w", err)
	}
	return nil
}

// GetContext returns the saved timezone and location, or empty values when unset.
func (s *Store) GetContext(ctx context.Context) (nowctx.Settings, error) {
	var c nowctx.Settings
	err := s.db.QueryRowContext(ctx, `SELECT timezone, location FROM user_context WHERE id = 1`).Scan(&c.Timezone, &c.Location)
	if errors.Is(err, sql.ErrNoRows) {
		return nowctx.Settings{}, nil
	}
	if err != nil {
		return nowctx.Settings{}, fmt.Errorf("read user context: %w", err)
	}
	return c, nil
}

// SetContext validates and saves the timezone and location together.
func (s *Store) SetContext(ctx context.Context, c nowctx.Settings) error {
	loc, ok := nowctx.CleanLocation(c.Location)
	if !ok || loc != c.Location || !nowctx.ValidTimezone(c.Timezone) {
		return fmt.Errorf("%w: timezone or location", ErrInvalid)
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO user_context (id, timezone, location) VALUES (1, ?, ?)
		ON CONFLICT(id) DO UPDATE SET timezone = excluded.timezone, location = excluded.location`, c.Timezone, c.Location)
	if err != nil {
		return fmt.Errorf("write user context: %w", err)
	}
	return nil
}

// validText checks UTF-8, NUL and byte-length constraints without truncation.
func validText(text string, max int) bool {
	return utf8.ValidString(text) && len(text) <= max && !strings.ContainsRune(text, '\x00')
}
