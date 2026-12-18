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

// SearchOthers searches the user's other chats. Hits carry the chat's
// id and title. Like Search it skips tool calls, results and named events but
// includes worker completions. All the words must match; when that finds
// nothing, any one word may match, so a loosely worded query still returns
// something. The exclusive afterID cursor is the ID of the last hit from the
// previous page.
func SearchOthers(ctx context.Context, db *sql.DB, current, query string, afterID int64, limit int) ([]SearchHit, error) {
	if current == "" || len(current) > 1024 || !utf8.ValidString(current) || strings.ContainsRune(current, 0) ||
		!utf8.ValidString(query) || len(query) > SearchMaxQueryBytes || strings.ContainsRune(query, 0) ||
		afterID < 0 || limit < 1 || limit > SearchMaxPage {
		return nil, errors.New("invalid conversation search query or page")
	}
	words := ftsTerms(query)
	if len(words) == 0 || len(words) > SearchMaxTerms {
		return nil, errors.New("invalid conversation search terms")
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

// searchOthers runs one full-text match over the other chats.
func searchOthers(ctx context.Context, db *sql.DB, current, match string, afterID int64, limit int) ([]SearchHit, error) {
	rows, err := db.QueryContext(ctx, `SELECT t.id, t.kind,
		CASE WHEN length(CAST(t.content AS BLOB)) > ? THEN snippet(conversation_turns_fts, 0, '', '', '...', 32)
		 ELSE CAST(t.content AS BLOB) END,
		length(CAST(t.content AS BLOB)) > ?, c.id, c.title
		FROM conversation_turns_fts f
		JOIN conversation_turns t ON t.id = f.rowid
		JOIN conversations c ON c.id = t.conversation_id
		WHERE conversation_turns_fts MATCH ? AND t.id > ? AND t.kind IN ('user','assistant','review')
		AND (coalesce(t.name,'')='' OR (t.kind='user' AND t.name='worker_completion'))
		AND (t.kind<>'assistant' OR trim(t.content)<>'NO_REPLY')
		AND c.id != ?
		ORDER BY t.id LIMIT ?`, SearchMaxExcerptBytes, SearchMaxExcerptBytes,
		match, afterID, current, limit)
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
		hit.Excerpt, hit.Truncated = cutText(hit.Excerpt, SearchMaxExcerptBytes, hit.Truncated)
		hits = append(hits, hit)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate conversation search: %w", err)
	}
	return hits, nil
}
