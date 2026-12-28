// Package workspaces stores named groups of conversations, each with its own
// editable instructions. The instructions are user configuration for the chat
// agent only: they cannot approve tools or widen permissions, and they are
// never sent to workers (the architecture test forbids worker-side packages
// from importing this package). A conversation belongs to zero or one
// workspace; deleting a workspace keeps its conversations and moves them to none.
// One workspace can be system-owned (the Back Office, see docs/workspaces.md):
// Falco seeds it, the user cannot rename or delete it, chats cannot be moved
// into or out of it by hand, and a user message in one of its chats promotes
// the chat out of it into the global list — the only sanctioned way out.
package workspaces

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"falco/internal/library"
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
	// ErrSystem means the workspace is owned by Falco itself (the Back
	// Office): it cannot be renamed, deleted or edited, and chats cannot be
	// moved into it or out of it by hand — a user message in one of its chats
	// (Promote) is the only way out.
	ErrSystem = errors.New("workspace is owned by Falco")
	// ErrLibraryChoice is retained for compatibility; deletion preserves files.
	ErrLibraryChoice = errors.New("choose what happens to the workspace's library files")
)

// LibraryChoice retains the older deletion API. Files always survive deletion.
type LibraryChoice string

const (
	// LibraryUnset preserves files and removes only the workspace link.
	LibraryUnset LibraryChoice = ""
	// LibraryDelete is an obsolete choice rejected by Delete.
	LibraryDelete LibraryChoice = "delete"
	// LibraryPromote preserves files and any remaining workspace links.
	LibraryPromote LibraryChoice = "promote"
)

// Workspace is one group of conversations with its instructions.
type Workspace struct {
	ID           string
	Name         string
	Instructions string
	CreatedAt    string
	UpdatedAt    string
	// System marks the workspace Falco itself owns (the Back Office). The
	// user cannot rename, delete or edit it, and chats cannot be moved into
	// it or out of it by hand.
	System bool
	// Hidden is the user's choice to keep the workspace out of the chat
	// list. Hidden workspaces still exist and their chats still run.
	Hidden bool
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
	rows, err := s.db.QueryContext(ctx, `SELECT id, name, instructions, created_at, updated_at, system, hidden
		FROM workspaces ORDER BY name_key, id LIMIT ?`, MaxWorkspaces)
	if err != nil {
		return nil, fmt.Errorf("list workspaces: %w", err)
	}
	defer rows.Close()
	out := []Workspace{}
	for rows.Next() {
		var w Workspace
		if err := rows.Scan(&w.ID, &w.Name, &w.Instructions, &w.CreatedAt, &w.UpdatedAt, &w.System, &w.Hidden); err != nil {
			return nil, fmt.Errorf("list workspaces: %w", err)
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

// Get returns one workspace, or ErrNotFound.
func (s *Store) Get(ctx context.Context, id string) (Workspace, error) {
	var w Workspace
	err := s.db.QueryRowContext(ctx, `SELECT id, name, instructions, created_at, updated_at, system, hidden
		FROM workspaces WHERE id = ?`, id).Scan(&w.ID, &w.Name, &w.Instructions, &w.CreatedAt, &w.UpdatedAt, &w.System, &w.Hidden)
	if errors.Is(err, sql.ErrNoRows) {
		return Workspace{}, ErrNotFound
	}
	if err != nil {
		return Workspace{}, fmt.Errorf("read workspace: %w", err)
	}
	return w, nil
}

// systemQuery reads the system-owned workspace (the Back Office).
const systemQuery = `SELECT id, name, instructions, created_at, updated_at, system, hidden
	FROM workspaces WHERE system = 1 ORDER BY created_at, id LIMIT 1`

// scanSystem reads one system-workspace row, mapping an empty result to
// ErrNotFound.
func scanSystem(row *sql.Row) (Workspace, error) {
	var w Workspace
	err := row.Scan(&w.ID, &w.Name, &w.Instructions, &w.CreatedAt, &w.UpdatedAt, &w.System, &w.Hidden)
	if errors.Is(err, sql.ErrNoRows) {
		return Workspace{}, ErrNotFound
	}
	if err != nil {
		return Workspace{}, fmt.Errorf("read system workspace: %w", err)
	}
	return w, nil
}

// System returns the system-owned workspace (the Back Office), or ErrNotFound
// when the database has none (a database opened before schema version 86).
func (s *Store) System(ctx context.Context) (Workspace, error) {
	return scanSystem(s.db.QueryRowContext(ctx, systemQuery))
}

// SystemTx returns the system-owned workspace read inside tx, for a caller
// that already holds a write transaction on the single database connection.
func (s *Store) SystemTx(ctx context.Context, tx *sql.Tx) (Workspace, error) {
	return scanSystem(tx.QueryRowContext(ctx, systemQuery))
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

// Update renames a workspace and replaces its instructions together. A
// system-owned workspace refuses the change with ErrSystem: its name and
// notice text are Falco's, not the user's.
func (s *Store) Update(ctx context.Context, id, name, instructions string) (Workspace, error) {
	name, ok := CleanName(name)
	if !ok || !validInstructions(instructions) {
		return Workspace{}, ErrInvalid
	}
	current, err := s.Get(ctx, id)
	if err != nil {
		return Workspace{}, err
	}
	if current.System {
		return Workspace{}, ErrSystem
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

// Delete removes a workspace while keeping its conversations, Library files
// and plugin records. A Library file simply loses the deleted workspace tag.
// A system-owned workspace refuses with ErrSystem.
func (s *Store) Delete(ctx context.Context, id string, files LibraryChoice) error {
	if files != LibraryUnset && files != LibraryPromote {
		return ErrInvalid
	}
	current, err := s.Get(ctx, id)
	if err != nil {
		return err
	}
	if current.System {
		return ErrSystem
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("delete workspace: %w", err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE conversations SET workspace_id = NULL WHERE workspace_id = ?`, id); err != nil {
		return fmt.Errorf("delete workspace: %w", err)
	}
	if err := library.PromoteWorkspaceTx(ctx, tx, id); err != nil {
		return err
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM workspaces WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("delete workspace: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return tx.Commit()
}

// LibraryFiles counts the library files only this workspace holds, the ones
// the user must decide about before deleting it. Files shared with other
// workspaces are not counted.
func (s *Store) LibraryFiles(ctx context.Context, id string) (int, error) {
	return library.CountWorkspace(ctx, s.db, id)
}

// systemOfTx reports whether the conversation currently sits in a system-owned
// workspace, read inside tx for a caller that holds the write transaction.
// exists is false when the conversation is unknown. Errors are returned
// unwrapped so each caller words them for its own operation.
func systemOfTx(ctx context.Context, tx *sql.Tx, conversationID string) (inSystem, exists bool, err error) {
	var workspaceID sql.NullString
	err = tx.QueryRowContext(ctx, `SELECT workspace_id FROM conversations WHERE id = ?`, conversationID).Scan(&workspaceID)
	if errors.Is(err, sql.ErrNoRows) {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	if !workspaceID.Valid {
		return false, true, nil
	}
	var system int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM workspaces WHERE id = ? AND system = 1`, workspaceID.String).Scan(&system); err != nil {
		return false, false, err
	}
	return system > 0, true, nil
}

// SetConversation moves a conversation into a workspace, or out of any
// workspace when workspaceID is empty. Moving a chat into or out of a
// system-owned workspace by hand is refused with ErrSystem: the Back Office
// fills only through triggers, and a user message in one of its chats
// (Promote) is the only sanctioned way out. A hand move out would strand the
// chat — the global list hides event-only chats and the prune sweeper only
// scans the Back Office — so it is refused in both directions.
func (s *Store) SetConversation(ctx context.Context, conversationID, workspaceID string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("move conversation: %w", err)
	}
	defer tx.Rollback()
	var target any
	if workspaceID != "" {
		var system int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM workspaces WHERE id = ? AND system = 1`, workspaceID).Scan(&system); err != nil {
			return fmt.Errorf("move conversation: %w", err)
		}
		if system > 0 {
			return ErrSystem
		}
		var found int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM workspaces WHERE id = ?`, workspaceID).Scan(&found); err != nil {
			return fmt.Errorf("move conversation: %w", err)
		}
		if found == 0 {
			return ErrNotFound
		}
		target = workspaceID
	}
	inSystem, exists, err := systemOfTx(ctx, tx, conversationID)
	if err != nil {
		return fmt.Errorf("move conversation: %w", err)
	}
	if !exists {
		return ErrConversationNotFound
	}
	if inSystem {
		return ErrSystem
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
// any conversation does not exist, nothing is changed. Moving chats into or
// out of a system-owned workspace is refused with ErrSystem, as in
// SetConversation, and again nothing is changed.
func (s *Store) SetConversations(ctx context.Context, conversationIDs []string, workspaceID string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("move conversations: %w", err)
	}
	defer tx.Rollback()
	var target any
	if workspaceID != "" {
		var system int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM workspaces WHERE id = ? AND system = 1`, workspaceID).Scan(&system); err != nil {
			return fmt.Errorf("move conversations: %w", err)
		}
		if system > 0 {
			return ErrSystem
		}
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
		inSystem, exists, err := systemOfTx(ctx, tx, id)
		if err != nil {
			return fmt.Errorf("move conversations: %w", err)
		}
		if !exists {
			return ErrConversationNotFound
		}
		if inSystem {
			return ErrSystem
		}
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

// SetHidden saves the user's choice to keep a workspace out of the chat list.
// The workspace and its chats keep existing and running; only the listing
// hides them. It answers ErrNotFound for an unknown workspace.
func (s *Store) SetHidden(ctx context.Context, id string, hidden bool) error {
	res, err := s.db.ExecContext(ctx, `UPDATE workspaces SET hidden = ?, updated_at = ? WHERE id = ?`,
		hidden, time.Now().UTC().Format(time.RFC3339Nano), id)
	if err != nil {
		return fmt.Errorf("hide workspace: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// Promote moves a conversation out of a system-owned workspace into the global
// list (no workspace), which is what a user message in a Back Office chat
// does. It is the only sanctioned way out of a system-owned workspace; the
// hand-move endpoints refuse it (ErrSystem). It reports whether the chat
// moved; a chat in no workspace or in a user's own workspace is left alone.
func (s *Store) Promote(ctx context.Context, conversationID string) (bool, error) {
	return promote(ctx, s.db, conversationID)
}

// PromoteTx makes promotion commit with the user message that caused it.
func (s *Store) PromoteTx(ctx context.Context, tx *sql.Tx, conversationID string) (bool, error) {
	return promote(ctx, tx, conversationID)
}

// promote moves a system chat into the global list and reports whether it moved.
func promote(ctx context.Context, db interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}, conversationID string) (bool, error) {
	res, err := db.ExecContext(ctx, `UPDATE conversations SET workspace_id = NULL
		WHERE id = ? AND workspace_id IN (SELECT id FROM workspaces WHERE system = 1)`, conversationID)
	if err != nil {
		return false, fmt.Errorf("promote conversation: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("promote conversation: %w", err)
	}
	return n > 0, nil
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
