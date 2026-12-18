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

// SearchHit identifies a transcript turn and contains an untrusted excerpt.
type SearchHit struct {
	ID        int64
	Kind      string
	Excerpt   string
	Truncated bool
	// ConversationID and Title are set only by SearchOthers, to say which chat a hit came from.
	ConversationID string `json:",omitempty"`
	Title          string `json:",omitempty"`
}

// ftsTerms quotes whitespace-separated query terms for literal FTS matching.
func ftsTerms(query string) []string {
	words := strings.Fields(query)
	for i, word := range words {
		words[i] = `"` + strings.ReplaceAll(word, `"`, `""`) + `"`
	}
	return words
}

// Search returns matching durable turns from one conversation in ID order.
// Tool calls, tool results and named events are skipped. Worker completions
// remain searchable as untrusted chat text.
// The exclusive afterID cursor is the ID of the last hit from the previous page.
func Search(ctx context.Context, db *sql.DB, conversationID, query string, afterID int64, limit int) ([]SearchHit, error) {
	if conversationID == "" || len(conversationID) > 1024 || !utf8.ValidString(conversationID) ||
		strings.ContainsRune(conversationID, 0) || !utf8.ValidString(query) ||
		len(query) > SearchMaxQueryBytes || strings.ContainsRune(query, 0) ||
		afterID < 0 || limit < 1 || limit > SearchMaxPage {
		return nil, errors.New("invalid conversation search query or page")
	}
	words := ftsTerms(query)
	if len(words) == 0 || len(words) > SearchMaxTerms {
		return nil, errors.New("invalid conversation search terms")
	}
	var exists bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM conversations WHERE id = ?)`, conversationID).Scan(&exists); err != nil {
		return nil, fmt.Errorf("check conversation: %w", err)
	}
	if !exists {
		return nil, ErrNotFound
	}
	rows, err := db.QueryContext(ctx, `SELECT t.id, t.kind,
		CASE WHEN length(CAST(t.content AS BLOB)) > ? THEN snippet(conversation_turns_fts, 0, '', '', '...', 32)
		 ELSE CAST(t.content AS BLOB) END,
		length(CAST(t.content AS BLOB)) > ?
		FROM conversation_turns_fts f JOIN conversation_turns t ON t.id = f.rowid
		WHERE conversation_turns_fts MATCH ? AND t.conversation_id = ? AND t.id > ?
		AND t.kind IN ('user', 'assistant', 'review') AND (coalesce(t.name, '') = '' OR (t.kind = 'user' AND t.name = 'worker_completion'))
		AND (t.kind <> 'assistant' OR trim(t.content) <> 'NO_REPLY')
		ORDER BY t.id LIMIT ?`, SearchMaxExcerptBytes, SearchMaxExcerptBytes,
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
		hit.Excerpt, hit.Truncated = cutText(hit.Excerpt, SearchMaxExcerptBytes, hit.Truncated)
		hits = append(hits, hit)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate conversation search: %w", err)
	}
	return hits, nil
}
