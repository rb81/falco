// This file lets the agent search the user's other chats, so something said in
// an earlier conversation can be found again.
package inbox

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

// SearchOthers searches the other chats in the same workspace as current (or
// the chats without a workspace, when current has none). Hits carry the chat's
// id and title. Like Search it skips tool calls and results. All the words must
// match; when that finds nothing, any one word may match, so a loosely worded
// query still returns something. The exclusive afterID cursor is the ID of the
// last hit from the previous page.
func SearchOthers(ctx context.Context, db *sql.DB, current, query string, afterID int64, limit int) ([]SearchHit, error) {
	if current == "" || len(current) > 1024 || !utf8.ValidString(current) || strings.ContainsRune(current, 0) ||
		!utf8.ValidString(query) || len(query) > SearchMaxQueryBytes || strings.ContainsRune(query, 0) ||
		afterID < 0 || limit < 1 || limit > SearchMaxPage {
		return nil, errors.New("invalid conversation search query or page")
	}
	words := strings.Fields(query)
	if len(words) == 0 || len(words) > SearchMaxTerms {
		return nil, errors.New("invalid conversation search terms")
	}
	for i, word := range words {
		words[i] = `"` + strings.ReplaceAll(word, `"`, `""`) + `"`
	}
	var exists bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM conversations WHERE id = ?)`, current).Scan(&exists); err != nil {
		return nil, fmt.Errorf("check conversation: %w", err)
	}
	if !exists {
		return nil, ErrNotFound
	}
	hits, err := searchOthers(ctx, db, current, strings.Join(words, " AND "), afterID, limit)
	if err != nil || len(hits) > 0 || len(words) == 1 {
		return hits, err
	}
	return searchOthers(ctx, db, current, strings.Join(words, " OR "), afterID, limit)
}

// searchOthers runs one full-text match over the other chats of the workspace.
func searchOthers(ctx context.Context, db *sql.DB, current, match string, afterID int64, limit int) ([]SearchHit, error) {
	// Slice bytes instead of TEXT so embedded NULs do not cut the excerpt short.
	rows, err := db.QueryContext(ctx, `SELECT t.id, t.kind, substr(CAST(t.content AS BLOB), 1, ?),
		length(CAST(t.content AS BLOB)) > ?, c.id, c.title
		FROM conversation_turns_fts f
		JOIN conversation_turns t ON t.id = f.rowid
		JOIN conversations c ON c.id = t.conversation_id
		WHERE conversation_turns_fts MATCH ? AND t.id > ? AND t.kind NOT IN ('call', 'tool')
		AND c.id != ? AND c.workspace_id IS (SELECT workspace_id FROM conversations WHERE id = ?)
		ORDER BY t.id LIMIT ?`, SearchMaxExcerptBytes+1, SearchMaxExcerptBytes,
		match, afterID, current, current, limit)
	if err != nil {
		return nil, fmt.Errorf("search other conversations: %w", err)
	}
	defer rows.Close()
	var hits []SearchHit
	for rows.Next() {
		var hit SearchHit
		var title sql.NullString
		if err := rows.Scan(&hit.ID, &hit.Kind, &hit.Excerpt, &hit.Truncated, &hit.ConversationID, &title); err != nil {
			return nil, fmt.Errorf("scan conversation search: %w", err)
		}
		hit.Title = title.String
		hit.Excerpt = strings.ToValidUTF8(hit.Excerpt, "�")
		if len(hit.Excerpt) > SearchMaxExcerptBytes {
			hit.Truncated = true
			hit.Excerpt = hit.Excerpt[:SearchMaxExcerptBytes]
			for !utf8.ValidString(hit.Excerpt) {
				hit.Excerpt = hit.Excerpt[:len(hit.Excerpt)-1]
			}
		}
		hits = append(hits, hit)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate conversation search: %w", err)
	}
	return hits, nil
}
