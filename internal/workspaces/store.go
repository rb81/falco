// Package workspaces stores named groups of conversations, each with its own
// editable instructions. The instructions are user configuration for the chat
// agent only: they cannot approve tools or widen permissions, and they are
// never sent to workers (the architecture test forbids worker-side packages
// from importing this package). A conversation belongs to zero or one
// workspace; deleting a workspace keeps its conversations and moves them to none.
package workspaces

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"falco/internal/library"
	"falco/internal/records"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	// MaxNameBytes bounds a workspace name.
	MaxNameBytes = 80
	// MaxInstructionsBytes bounds a workspace's instructions, like the general instructions.
	MaxInstructionsBytes = 16384
	// MaxWorkspaces bounds how many workspaces exist, so lists stay small.
	MaxWorkspaces = 200
)

var (
	// ErrInvalid means a name or instruction text breaks the rules.
	ErrInvalid = errors.New("invalid workspace")
	// ErrExists means another workspace already has that name (ignoring case).
	ErrExists = errors.New("workspace name already used")
	// ErrNotFound means the workspace does not exist.
	ErrNotFound = errors.New("workspace not found")
	// ErrConversationNotFound means the conversation does not exist.
	ErrConversationNotFound = errors.New("conversation not found")
	// ErrLimit means the maximum number of workspaces is reached.
	ErrLimit = errors.New("too many workspaces")
	// ErrLibraryChoice means the workspace has library files and the caller did
	// not say what to do with them. Deleting a user's files is never a default.
	ErrLibraryChoice = errors.New("choose what happens to the workspace's library files")
)

// LibraryChoice says what workspace deletion does with the library files that
// are tagged with the workspace.
type LibraryChoice string

const (
	// LibraryUnset is for callers that did not choose. It works only when the
	// workspace has no library files.
	LibraryUnset LibraryChoice = ""
	// LibraryDelete deletes the files with their text and vectors.
	LibraryDelete LibraryChoice = "delete"
	// LibraryPromote keeps the files and makes them global.
	LibraryPromote LibraryChoice = "promote"
)

// Workspace is one group of conversations with its instructions.
type Workspace struct {
	ID           string
	Name         string
	Instructions string
	CreatedAt    string
	UpdatedAt    string
}

// Store reads and writes workspaces in a caller-owned, migrated database.
type Store struct {
	db *sql.DB
}

// New uses a database opened through storage.Open.
func New(db *sql.DB) *Store {
	return &Store{db: db}
}

// CleanName trims a name and checks it is one line of valid text within the limit.
func CleanName(name string) (string, bool) {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > MaxNameBytes || !utf8.ValidString(name) {
		return "", false
	}
	for _, r := range name {
		// Control characters and Unicode line breaks would split the name over lines.
		if unicode.IsControl(r) || unicode.In(r, unicode.Zl, unicode.Zp) {
			return "", false
		}
	}
	return name, true
}

// validInstructions applies the general-instruction text rules: valid UTF-8,
// no NUL and within the byte limit. Text is never truncated; empty is allowed.
func validInstructions(text string) bool {
	return utf8.ValidString(text) && len(text) <= MaxInstructionsBytes && !strings.ContainsRune(text, 0)
}

// List returns every workspace ordered by name.
func (s *Store) List(ctx context.Context) ([]Workspace, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, name, instructions, created_at, updated_at
		FROM workspaces ORDER BY name_key, id LIMIT ?`, MaxWorkspaces)
	if err != nil {
		return nil, fmt.Errorf("list workspaces: %w", err)
	}
	defer rows.Close()
	out := []Workspace{}
	for rows.Next() {
		var w Workspace
		if err := rows.Scan(&w.ID, &w.Name, &w.Instructions, &w.CreatedAt, &w.UpdatedAt); err != nil {
			return nil, fmt.Errorf("list workspaces: %w", err)
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

// Get returns one workspace, or ErrNotFound.
func (s *Store) Get(ctx context.Context, id string) (Workspace, error) {
	var w Workspace
	err := s.db.QueryRowContext(ctx, `SELECT id, name, instructions, created_at, updated_at
		FROM workspaces WHERE id = ?`, id).Scan(&w.ID, &w.Name, &w.Instructions, &w.CreatedAt, &w.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Workspace{}, ErrNotFound
	}
	if err != nil {
		return Workspace{}, fmt.Errorf("read workspace: %w", err)
	}
	return w, nil
}

// Create adds a workspace. The name must be unique ignoring case.
func (s *Store) Create(ctx context.Context, name, instructions string) (Workspace, error) {
	name, ok := CleanName(name)
	if !ok || !validInstructions(instructions) {
		return Workspace{}, ErrInvalid
	}
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return Workspace{}, fmt.Errorf("generate workspace ID: %w", err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	w := Workspace{ID: hex.EncodeToString(raw), Name: name, Instructions: instructions, CreatedAt: now, UpdatedAt: now}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Workspace{}, fmt.Errorf("create workspace: %w", err)
	}
	defer tx.Rollback()
	var count int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM workspaces`).Scan(&count); err != nil {
		return Workspace{}, fmt.Errorf("create workspace: %w", err)
	}
	if count >= MaxWorkspaces {
		return Workspace{}, ErrLimit
	}
	if err := insertOrConflict(tx.ExecContext(ctx, `INSERT INTO workspaces
		(id, name, name_key, instructions, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?)`,
		w.ID, w.Name, nameKey(name), w.Instructions, now, now)); err != nil {
		return Workspace{}, err
	}
	if err := tx.Commit(); err != nil {
		return Workspace{}, fmt.Errorf("create workspace: %w", err)
	}
	return w, nil
}

// Update renames a workspace and replaces its instructions together.
func (s *Store) Update(ctx context.Context, id, name, instructions string) (Workspace, error) {
	name, ok := CleanName(name)
	if !ok || !validInstructions(instructions) {
		return Workspace{}, ErrInvalid
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	res, err := s.db.ExecContext(ctx, `UPDATE workspaces SET name = ?, name_key = ?, instructions = ?, updated_at = ?
		WHERE id = ?`, name, nameKey(name), instructions, now, id)
	if err := insertOrConflict(res, err); err != nil {
		return Workspace{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return Workspace{}, ErrNotFound
	}
	return s.Get(ctx, id)
}

// Delete removes a workspace. Its conversations are kept and move to none.
// The move is explicit, so it does not depend on the foreign-key setting. If
// the workspace has library files, files must say to delete them or keep them
// as global files; otherwise nothing is changed and ErrLibraryChoice is returned.
// Only files tagged with this workspace alone need the choice: a file that has
// other workspaces just loses this tag.
func (s *Store) Delete(ctx context.Context, id string, files LibraryChoice) error {
	if files != LibraryUnset && files != LibraryDelete && files != LibraryPromote {
		return ErrInvalid
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("delete workspace: %w", err)
	}
	defer tx.Rollback()
	owned, err := library.CountWorkspace(ctx, tx, id)
	if err != nil {
		return err
	}
	if owned > 0 && files == LibraryUnset {
		return ErrLibraryChoice
	}
	if _, err := tx.ExecContext(ctx, `UPDATE conversations SET workspace_id = NULL WHERE workspace_id = ?`, id); err != nil {
		return fmt.Errorf("delete workspace: %w", err)
	}
	// Library files go first, while their tag rows still say which files this
	// workspace alone owns; deleting the workspace row would drop the tags.
	if files == LibraryPromote {
		err = library.PromoteWorkspaceTx(ctx, tx, id)
	} else {
		err = library.PurgeWorkspaceTx(ctx, tx, id)
	}
	if err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM workspaces WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("delete workspace: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	// Plugin records made in the workspace go with it, so they cannot
	// resurface under a new workspace or linger without an owner.
	if err := records.PurgeWorkspaceTx(ctx, tx, id); err != nil {
		return err
	}
	return tx.Commit()
}

// LibraryFiles counts the library files only this workspace holds, the ones
// the user must decide about before deleting it. Files shared with other
// workspaces are not counted.
func (s *Store) LibraryFiles(ctx context.Context, id string) (int, error) {
	return library.CountWorkspace(ctx, s.db, id)
}

// SetConversation moves a conversation into a workspace, or out of any
// workspace when workspaceID is empty.
func (s *Store) SetConversation(ctx context.Context, conversationID, workspaceID string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("move conversation: %w", err)
	}
	defer tx.Rollback()
	var target any
	if workspaceID != "" {
		var found int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM workspaces WHERE id = ?`, workspaceID).Scan(&found); err != nil {
			return fmt.Errorf("move conversation: %w", err)
		}
		if found == 0 {
			return ErrNotFound
		}
		target = workspaceID
	}
	res, err := tx.ExecContext(ctx, `UPDATE conversations SET workspace_id = ? WHERE id = ?`, target, conversationID)
	if err != nil {
		return fmt.Errorf("move conversation: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrConversationNotFound
	}
	return tx.Commit()
}

// SetConversations moves several conversations into a workspace (or out of any
// workspace when workspaceID is empty) in one transaction. If the workspace or
// any conversation does not exist, nothing is changed.
func (s *Store) SetConversations(ctx context.Context, conversationIDs []string, workspaceID string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("move conversations: %w", err)
	}
	defer tx.Rollback()
	var target any
	if workspaceID != "" {
		var found int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM workspaces WHERE id = ?`, workspaceID).Scan(&found); err != nil {
			return fmt.Errorf("move conversations: %w", err)
		}
		if found == 0 {
			return ErrNotFound
		}
		target = workspaceID
	}
	for _, id := range conversationIDs {
		res, err := tx.ExecContext(ctx, `UPDATE conversations SET workspace_id = ? WHERE id = ?`, target, id)
		if err != nil {
			return fmt.Errorf("move conversations: %w", err)
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrConversationNotFound
		}
	}
	return tx.Commit()
}

// InstructionsFor returns the instructions of the conversation's workspace,
// or empty text when it has none. A missing conversation also gives empty text.
func (s *Store) InstructionsFor(ctx context.Context, conversationID string) (string, error) {
	var text string
	err := s.db.QueryRowContext(ctx, `SELECT w.instructions FROM conversations c
		JOIN workspaces w ON w.id = c.workspace_id WHERE c.id = ?`, conversationID).Scan(&text)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read workspace instructions: %w", err)
	}
	return text, nil
}

// WorkspaceOf returns the id of the conversation's workspace, or empty when it
// has none or does not exist.
func (s *Store) WorkspaceOf(ctx context.Context, conversationID string) (string, error) {
	var id sql.NullString
	err := s.db.QueryRowContext(ctx, `SELECT workspace_id FROM conversations WHERE id = ?`, conversationID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read conversation workspace: %w", err)
	}
	return id.String, nil
}

// nameKey is the form of a name used to compare names ignoring case.
func nameKey(name string) string {
	return strings.ToLower(name)
}

// insertOrConflict maps a unique-name violation to ErrExists and passes other errors on.
func insertOrConflict(_ sql.Result, err error) error {
	if err == nil {
		return nil
	}
	if strings.Contains(err.Error(), "UNIQUE constraint failed") {
		return ErrExists
	}
	return fmt.Errorf("save workspace: %w", err)
}
