// Package skills stores bundled core instructions separately from user preferences.
package skills

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"
	"unicode/utf8"

	_ "modernc.org/sqlite"
)

const (
	// MaxIDBytes bounds the stable identifier used to look up a skill.
	MaxIDBytes = 128
	// MaxVersionBytes bounds the application's opaque bundle version.
	MaxVersionBytes = 128
	// MaxCoreBytes bounds each bundled instruction set.
	MaxCoreBytes = 65536
	// MaxPreferencesBytes bounds the separately editable user text.
	MaxPreferencesBytes = 16384
	// MaxBundleSkills bounds one transactional bundle update.
	MaxBundleSkills = 256
)

// ErrNotFound means no bundled core exists for the requested skill.
var ErrNotFound = errors.New("skill not found")

// ErrInvalid means an identifier, bundle or preference failed validation.
var ErrInvalid = errors.New("invalid skill data")

// CoreSkill is application-supplied text; never populate it from user input.
type CoreSkill struct {
	ID      string
	Version string
	Text    string
}

// Skill keeps core instructions and untrusted user preferences visibly separate.
type Skill struct {
	Core        CoreSkill
	Preferences string
}

// Store owns a SQLite connection and only the skills package's tables.
type Store struct {
	db *sql.DB
}

// Open opens a file (or :memory:) and initializes the skills schema atomically.
func Open(ctx context.Context, path string) (*Store, error) {
	if strings.TrimSpace(path) == "" || strings.ContainsRune(path, '\x00') {
		return nil, fmt.Errorf("%w: database path", ErrInvalid)
	}
	dsn := "file::memory:"
	if path != ":memory:" {
		absolute, err := filepath.Abs(path)
		if err != nil {
			return nil, fmt.Errorf("resolve skills path: %w", err)
		}
		dsn = (&url.URL{Scheme: "file", Path: absolute}).String()
	}
	dsn += "?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open skills database: %w", err)
	}
	db.SetMaxOpenConns(1)
	if err := initialize(ctx, db); err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db: db}, nil
}

// Close releases the store's database connection.
func (s *Store) Close() error {
	return s.db.Close()
}

// initialize uses a package-specific version without touching shared migrations.
func initialize(ctx context.Context, db *sql.DB) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin skills schema: %w", err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS skills_schema (
		id INTEGER PRIMARY KEY CHECK(id = 1), version INTEGER NOT NULL);
		INSERT INTO skills_schema(id, version) VALUES(1, 1) ON CONFLICT(id) DO NOTHING;`); err != nil {
		return fmt.Errorf("initialize skills version: %w", err)
	}
	var version int
	if err := tx.QueryRowContext(ctx, `SELECT version FROM skills_schema WHERE id = 1`).Scan(&version); err != nil {
		return fmt.Errorf("read skills version: %w", err)
	}
	if version != 1 {
		return fmt.Errorf("unsupported skills schema version %d", version)
	}
	if _, err := tx.ExecContext(ctx, schema); err != nil {
		return fmt.Errorf("initialize skills tables: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit skills schema: %w", err)
	}
	return nil
}

// validText enforces UTF-8 byte bounds without silently truncating caller data.
func validText(text string, max int, required bool) bool {
	return utf8.ValidString(text) && len(text) <= max &&
		!strings.ContainsRune(text, '\x00') && (!required || strings.TrimSpace(text) != "")
}

// validID rejects blank identifiers and ambiguous surrounding whitespace.
func validID(id string) bool {
	return validText(id, MaxIDBytes, true) && id == strings.TrimSpace(id)
}

// SeedBundle atomically inserts or replaces trusted bundled cores, preserving preferences.
// Supply application assets, including bundled first-party plugin frontmatter,
// never model, UI, third-party plugin or network input.
func (s *Store) SeedBundle(ctx context.Context, bundle []CoreSkill) error {
	if len(bundle) > MaxBundleSkills {
		return fmt.Errorf("%w: bundle size", ErrInvalid)
	}
	seen := make(map[string]bool, len(bundle))
	for _, core := range bundle {
		if !validID(core.ID) || !validText(core.Version, MaxVersionBytes, true) ||
			!validText(core.Text, MaxCoreBytes, true) || seen[core.ID] {
			return fmt.Errorf("%w: bundled core or duplicate identifier", ErrInvalid)
		}
		seen[core.ID] = true
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin skills bundle: %w", err)
	}
	defer tx.Rollback()
	for _, core := range bundle {
		if _, err := tx.ExecContext(ctx, `INSERT INTO skills_core(id, version, text)
			VALUES(?, ?, ?) ON CONFLICT(id) DO UPDATE
			SET version = excluded.version, text = excluded.text`,
			core.ID, core.Version, core.Text); err != nil {
			return fmt.Errorf("write bundled core: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit skills bundle: %w", err)
	}
	return nil
}

// Get returns separate core and preference fields, or ErrNotFound for an absent skill.
func (s *Store) Get(ctx context.Context, id string) (Skill, error) {
	if !validID(id) {
		return Skill{}, fmt.Errorf("%w: identifier", ErrInvalid)
	}
	var skill Skill
	err := s.db.QueryRowContext(ctx, selectSkills+` WHERE c.id = ?`, id).
		Scan(&skill.Core.ID, &skill.Core.Version, &skill.Core.Text, &skill.Preferences)
	if errors.Is(err, sql.ErrNoRows) {
		return Skill{}, ErrNotFound
	}
	if err != nil {
		return Skill{}, fmt.Errorf("read skill: %w", err)
	}
	return skill, nil
}

// List returns stored skills in identifier order, with an empty slice on a new store.
func (s *Store) List(ctx context.Context) ([]Skill, error) {
	rows, err := s.db.QueryContext(ctx, selectSkills+` ORDER BY c.id`)
	if err != nil {
		return nil, fmt.Errorf("list skills: %w", err)
	}
	defer rows.Close()
	skills := make([]Skill, 0)
	for rows.Next() {
		var skill Skill
		if err := rows.Scan(&skill.Core.ID, &skill.Core.Version, &skill.Core.Text, &skill.Preferences); err != nil {
			return nil, fmt.Errorf("read listed skill: %w", err)
		}
		skills = append(skills, skill)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate skills: %w", err)
	}
	return skills, nil
}

// SetPreferences changes only user text; an empty string clears it.
// An absent core returns ErrNotFound and cannot create a preferences-only skill.
func (s *Store) SetPreferences(ctx context.Context, id, text string) error {
	if !validID(id) || !validText(text, MaxPreferencesBytes, false) {
		return fmt.Errorf("%w: preferences or identifier", ErrInvalid)
	}
	result, err := s.db.ExecContext(ctx, `INSERT INTO skills_preferences(skill_id, text)
		SELECT id, ? FROM skills_core WHERE id = ?
		ON CONFLICT(skill_id) DO UPDATE SET text = excluded.text`, text, id)
	if err != nil {
		return fmt.Errorf("write skill preferences: %w", err)
	}
	count, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("check skill preferences: %w", err)
	}
	if count == 0 {
		return ErrNotFound
	}
	return nil
}

const selectSkills = `SELECT c.id, c.version, c.text, COALESCE(p.text, '')
	FROM skills_core c LEFT JOIN skills_preferences p ON p.skill_id = c.id`

const schema = `
CREATE TABLE IF NOT EXISTS skills_core (
 id TEXT PRIMARY KEY NOT NULL CHECK(length(CAST(id AS BLOB)) BETWEEN 1 AND 128),
 version TEXT NOT NULL CHECK(length(CAST(version AS BLOB)) BETWEEN 1 AND 128),
 text TEXT NOT NULL CHECK(length(CAST(text AS BLOB)) BETWEEN 1 AND 65536)
);
CREATE TABLE IF NOT EXISTS skills_preferences (
 skill_id TEXT PRIMARY KEY NOT NULL REFERENCES skills_core(id),
 text TEXT NOT NULL CHECK(length(CAST(text AS BLOB)) <= 16384)
);`
