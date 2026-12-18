// This file searches durable conversation turns without exposing an endpoint.
package inbox

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

const (
	// SearchMaxQueryBytes bounds the UTF-8 search query.
	SearchMaxQueryBytes = 1024
	// SearchMaxTerms bounds the number of whitespace-separated search terms.
	SearchMaxTerms = 32
	// SearchMaxPage bounds the number of returned turns.
	SearchMaxPage = 100
	// SearchMaxExcerptBytes bounds each returned content excerpt.
	SearchMaxExcerptBytes = 1024
)

// SearchHit identifies a transcript turn and contains an untrusted content prefix.
type SearchHit struct {
	ID        int64
	Kind      string
	Excerpt   string
	Truncated bool
	// ConversationID and Title are set only by SearchOthers, to say which chat a hit came from.
	ConversationID string `json:",omitempty"`
	Title          string `json:",omitempty"`
}

// Search returns matching durable turns from one conversation in ID order.
// Tool calls and tool results are skipped: a call holds the query that was
// just typed, so it would match itself and send the model in circles. Stored
// tool output is found with the results search instead.
// The exclusive afterID cursor is the ID of the last hit from the previous page.
func Search(ctx context.Context, db *sql.DB, conversationID, query string, afterID int64, limit int) ([]SearchHit, error) {
	if conversationID == "" || len(conversationID) > 1024 || !utf8.ValidString(conversationID) ||
		strings.ContainsRune(conversationID, 0) || !utf8.ValidString(query) ||
		len(query) > SearchMaxQueryBytes || strings.ContainsRune(query, 0) ||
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
	if err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM conversations WHERE id = ?)`, conversationID).Scan(&exists); err != nil {
		return nil, fmt.Errorf("check conversation: %w", err)
	}
	if !exists {
		return nil, ErrNotFound
	}
	// Slice bytes instead of TEXT so embedded NULs do not cut the excerpt short.
	rows, err := db.QueryContext(ctx, `SELECT t.id, t.kind, substr(CAST(t.content AS BLOB), 1, ?),
		length(CAST(t.content AS BLOB)) > ?
		FROM conversation_turns_fts f JOIN conversation_turns t ON t.id = f.rowid
		WHERE conversation_turns_fts MATCH ? AND t.conversation_id = ? AND t.id > ?
		AND t.kind IN ('user', 'assistant', 'review') AND coalesce(t.name, '') = '' AND (t.kind <> 'assistant' OR trim(t.content) <> 'NO_REPLY')
		ORDER BY t.id LIMIT ?`, SearchMaxExcerptBytes+1, SearchMaxExcerptBytes,
		strings.Join(words, " AND "), conversationID, afterID, limit)
	if err != nil {
		return nil, fmt.Errorf("search conversation: %w", err)
	}
	defer rows.Close()
	var hits []SearchHit
	for rows.Next() {
		var hit SearchHit
		if err := rows.Scan(&hit.ID, &hit.Kind, &hit.Excerpt, &hit.Truncated); err != nil {
			return nil, fmt.Errorf("scan conversation search: %w", err)
		}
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
