// This file serves the agent's unified search and its chat reader. It searches
// the durable turns of this chat or of every chat the asker may see, newest
// first, and reads a few turns around a hit.
package inbox

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

// ReadMaxTurnBytes bounds the text of one turn returned by ReadAround.
const ReadMaxTurnBytes = 4000

// ReadMaxAround bounds how many turns before and after the chosen one are read.
const ReadMaxAround = 4

// Turn is one stored turn returned by ReadAround. Text is untrusted.
type Turn struct {
	ID        int64
	Kind      string
	Text      string
	Truncated bool
}

// validChatArgs checks the shared limits of the two functions below.
func validChatArgs(current string) bool {
	return current != "" && len(current) <= 1024 && utf8.ValidString(current) && !strings.ContainsRune(current, 0)
}

// SearchChats finds matching turns, newest first. With all false it searches
// only the current chat. With all true it searches every chat. Tool calls,
// results and named events are skipped, as in Search. Worker completions are
// searchable as untrusted chat text. All words must match; when that finds
// nothing, any one word may. offset and limit page the list.
func SearchChats(ctx context.Context, db *sql.DB, current string, all bool, query string, offset, limit int) ([]SearchHit, error) {
	if !validChatArgs(current) || !utf8.ValidString(query) || len(query) > SearchMaxQueryBytes ||
		strings.ContainsRune(query, 0) || offset < 0 || limit < 1 || limit > SearchMaxPage {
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
	match := strings.Join(words, " AND ")
	hits, err := searchChats(ctx, db, current, all, match, offset, limit)
	if err != nil || len(hits) > 0 || len(words) == 1 {
		return hits, err
	}
	// Choose the same match rule for every page, even past the last all-word hit.
	if offset > 0 {
		first, err := searchChats(ctx, db, current, all, match, 0, 1)
		if err != nil || len(first) > 0 {
			return hits, err
		}
	}
	return searchChats(ctx, db, current, all, strings.Join(words, " OR "), offset, limit)
}

// searchChats runs one full-text match, newest turn first.
func searchChats(ctx context.Context, db *sql.DB, current string, all bool, match string, offset, limit int) ([]SearchHit, error) {
	where := "t.conversation_id = ?"
	args := []any{SearchMaxExcerptBytes, SearchMaxExcerptBytes, match}
	if all {
		where = "1 = 1"
	} else {
		args = append(args, current)
	}
	args = append(args, limit, offset)
	rows, err := db.QueryContext(ctx, `SELECT t.id, t.kind,
		CASE WHEN length(CAST(t.content AS BLOB)) > ? THEN snippet(conversation_turns_fts, 0, '', '', '...', 32)
		 ELSE CAST(t.content AS BLOB) END,
		length(CAST(t.content AS BLOB)) > ?, c.id, c.title
		FROM conversation_turns_fts f
		JOIN conversation_turns t ON t.id = f.rowid
		JOIN conversations c ON c.id = t.conversation_id
		WHERE conversation_turns_fts MATCH ? AND t.kind IN ('user', 'assistant', 'review')
		AND (coalesce(t.name, '') = '' OR (t.kind = 'user' AND t.name = 'worker_completion'))
		AND (t.kind <> 'assistant' OR trim(t.content) <> 'NO_REPLY') AND `+where+`
		ORDER BY t.id DESC LIMIT ? OFFSET ?`, args...)
	if err != nil {
		return nil, fmt.Errorf("search conversations: %w", err)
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

// cutText makes text valid UTF-8 and at most limit bytes long.
func cutText(text string, limit int, truncated bool) (string, bool) {
	text = strings.ToValidUTF8(text, "�")
	if len(text) > limit {
		truncated = true
		text = text[:limit]
		for !utf8.ValidString(text) {
			text = text[:len(text)-1]
		}
	}
	return text, truncated
}

// ReadAround returns up to before turns before and after turns after the turn
// turnID, with that turn itself, from chat chatID in time order. Both chats
// must exist and the turn must belong to the requested chat. Tool calls and
// results are skipped.
func ReadAround(ctx context.Context, db *sql.DB, current, chatID string, turnID int64, before, after int) ([]Turn, error) {
	if !validChatArgs(current) || !validChatArgs(chatID) || turnID < 1 ||
		before < 0 || before > ReadMaxAround || after < 0 || after > ReadMaxAround {
		return nil, errors.New("invalid chat read")
	}
	var allowed bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM conversations WHERE id = ?1)
		AND EXISTS(SELECT 1 FROM conversations WHERE id = ?2)
		AND EXISTS(SELECT 1 FROM conversation_turns WHERE id = ?3 AND conversation_id = ?1 AND kind NOT IN ('call', 'tool'))`,
		chatID, current, turnID).Scan(&allowed); err != nil {
		return nil, fmt.Errorf("check chat: %w", err)
	}
	if !allowed {
		return nil, ErrNotFound
	}
	rows, err := db.QueryContext(ctx, `SELECT id,
		CASE WHEN kind = 'user' AND inbox_id IS NOT NULL AND name = 'event' THEN 'event' ELSE kind END,
		substr(CAST(content AS BLOB), 1, ?5), length(CAST(content AS BLOB)) > ?6
		FROM conversation_turns WHERE id IN (
		 SELECT id FROM (SELECT id FROM conversation_turns WHERE conversation_id = ?1 AND id < ?2 AND kind NOT IN ('call', 'tool')
		  ORDER BY id DESC LIMIT ?3)
		 UNION SELECT ?2
		 UNION SELECT id FROM (SELECT id FROM conversation_turns WHERE conversation_id = ?1 AND id > ?2 AND kind NOT IN ('call', 'tool')
		  ORDER BY id LIMIT ?4))
		ORDER BY id`, chatID, turnID, before, after, ReadMaxTurnBytes+1, ReadMaxTurnBytes)
	if err != nil {
		return nil, fmt.Errorf("read chat: %w", err)
	}
	defer rows.Close()
	var turns []Turn
	for rows.Next() {
		var t Turn
		if err := rows.Scan(&t.ID, &t.Kind, &t.Text, &t.Truncated); err != nil {
			return nil, fmt.Errorf("scan chat turn: %w", err)
		}
		t.Text, t.Truncated = cutText(t.Text, ReadMaxTurnBytes, t.Truncated)
		turns = append(turns, t)
	}
	return turns, rows.Err()
}
