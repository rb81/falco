// This file installs and validates the authentication and skills tables.
package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"unicode"
)

// auxiliaryTable holds the one authoritative definition of a supported table.
type auxiliaryTable struct {
	name string
	sql  string
}

var authTables = []auxiliaryTable{
	{"auth_admin", `CREATE TABLE auth_admin (
			id INTEGER PRIMARY KEY CHECK(id = 1),
			password_hash TEXT NOT NULL CHECK(typeof(password_hash) = 'text')
		)`},
	{"auth_sessions", `CREATE TABLE auth_sessions (
			token_digest BLOB PRIMARY KEY NOT NULL CHECK(typeof(token_digest) = 'blob' AND length(token_digest) = 32),
			expires_at INTEGER NOT NULL CHECK(typeof(expires_at) = 'integer')
		)`},
}

var skillsTables = []auxiliaryTable{
	{"skills_core", `CREATE TABLE skills_core (
 id TEXT PRIMARY KEY NOT NULL CHECK(length(CAST(id AS BLOB)) BETWEEN 1 AND 128),
 version TEXT NOT NULL CHECK(length(CAST(version AS BLOB)) BETWEEN 1 AND 128),
 text TEXT NOT NULL CHECK(length(CAST(text AS BLOB)) BETWEEN 1 AND 65536)
)`},
	{"skills_preferences", `CREATE TABLE skills_preferences (
 skill_id TEXT PRIMARY KEY NOT NULL REFERENCES skills_core(id),
 text TEXT NOT NULL CHECK(length(CAST(text AS BLOB)) <= 16384)
)`},
}

var instructionsTables = []auxiliaryTable{
	{"agent_instructions", `CREATE TABLE agent_instructions (
 id INTEGER PRIMARY KEY CHECK(id = 1),
 personality TEXT NOT NULL CHECK(typeof(personality) = 'text' AND length(CAST(personality AS BLOB)) <= 16384),
 general_instructions TEXT NOT NULL CHECK(typeof(general_instructions) = 'text' AND length(CAST(general_instructions AS BLOB)) <= 16384)
)`},
}

var legacySkillsVersion = auxiliaryTable{"skills_schema", `CREATE TABLE skills_schema (
		id INTEGER PRIMARY KEY CHECK(id = 1), version INTEGER NOT NULL)`}

// installAuxiliarySchemas adopts or validates recognized complete schemas.
// Validation requires all tables and never recreates missing version-5 tables.
func installAuxiliarySchemas(ctx context.Context, tx *sql.Tx, required bool) error {
	legacy, err := tableMatches(ctx, tx, legacySkillsVersion)
	if err != nil {
		return err
	}
	if legacy {
		var count, version int
		if err := tx.QueryRowContext(ctx, `SELECT count(*), coalesce(max(version), 0) FROM skills_schema WHERE id = 1`).Scan(&count, &version); err != nil {
			return fmt.Errorf("read skills version: %w", err)
		}
		var total int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM skills_schema`).Scan(&total); err != nil {
			return fmt.Errorf("read skills version: %w", err)
		}
		if count != 1 || total != 1 || version != 1 {
			return fmt.Errorf("unsupported or invalid skills schema version %d", version)
		}
	}
	if err := installTableGroup(ctx, tx, authTables, required); err != nil {
		return err
	}
	if err := installTableGroup(ctx, tx, skillsTables, required || legacy); err != nil {
		return err
	}
	var violations int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM pragma_foreign_key_check('skills_preferences')`).Scan(&violations); err != nil {
		return fmt.Errorf("check skills references: %w", err)
	}
	if violations != 0 {
		return fmt.Errorf("invalid skills references")
	}
	return nil
}

// installTableGroup creates an absent group and rejects incomplete or changed groups.
func installTableGroup(ctx context.Context, tx *sql.Tx, tables []auxiliaryTable, required bool) error {
	found := 0
	for _, table := range tables {
		exists, err := tableMatches(ctx, tx, table)
		if err != nil {
			return err
		}
		if exists {
			found++
		}
	}
	if found != 0 && found != len(tables) || required && found != len(tables) {
		return fmt.Errorf("incomplete schema for %s", tables[0].name)
	}
	if found == 0 {
		for _, table := range tables {
			if _, err := tx.ExecContext(ctx, table.sql); err != nil {
				return fmt.Errorf("create %s: %w", table.name, err)
			}
		}
	}
	return nil
}

// tableMatches rejects unexpected definitions, including views and weaker constraints.
func tableMatches(ctx context.Context, tx *sql.Tx, table auxiliaryTable) (bool, error) {
	var kind string
	var definition sql.NullString
	err := tx.QueryRowContext(ctx, `SELECT type, sql FROM sqlite_master WHERE name = ? COLLATE NOCASE`, table.name).Scan(&kind, &definition)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("inspect %s: %w", table.name, err)
	}
	if kind != "table" || !definition.Valid || normalizeSchema(definition.String) != normalizeSchema(table.sql) {
		return false, fmt.Errorf("incompatible schema for %s", table.name)
	}
	return true, nil
}

// normalizeSchema ignores formatting and keyword case, but preserves string literals.
func normalizeSchema(s string) string {
	var out strings.Builder
	quoted := false
	space := false
	word := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !quoted && unicode.IsSpace(rune(c)) {
			space = true
			continue
		}
		nextWord := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_'
		if space && word && nextWord {
			out.WriteByte(' ')
		}
		space = false
		if c == '\'' {
			out.WriteByte(c)
			if quoted && i+1 < len(s) && s[i+1] == '\'' {
				i++
				out.WriteByte(s[i])
			} else {
				quoted = !quoted
			}
		} else if quoted {
			out.WriteByte(c)
		} else {
			out.WriteRune(unicode.ToLower(rune(c)))
		}
		word = !quoted && nextWord
	}
	return out.String()
}
