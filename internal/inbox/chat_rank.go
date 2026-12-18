// This file supplies complete chat rankings without loading every turn's text.
package inbox

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

const eligibleChatSQL = `t.kind IN ('user','assistant','review')
 AND (coalesce(t.name,'')='' OR (t.kind='user' AND t.name='worker_completion'))
 AND (t.kind<>'assistant' OR trim(t.content)<>'NO_REPLY')`

// SearchChatIDs returns every keyword-matching turn in newest-first order.
func SearchChatIDs(ctx context.Context, db *sql.DB, current string, all bool, query string) ([]int64, error) {
	if !validChatArgs(current) || !utf8.ValidString(query) || len(query) > SearchMaxQueryBytes || strings.ContainsRune(query, 0) {
		return nil, errors.New("invalid conversation search query")
	}
	words := ftsTerms(query)
	if len(words) == 0 || len(words) > SearchMaxTerms {
		return nil, errors.New("invalid conversation search terms")
	}
	var exists bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM conversations WHERE id=?)`, current).Scan(&exists); err != nil {
		return nil, fmt.Errorf("check conversation: %w", err)
	}
	if !exists {
		return nil, ErrNotFound
	}
	find := func(match string) ([]int64, error) {
		rows, err := db.QueryContext(ctx, `SELECT t.id FROM conversation_turns_fts f
 JOIN conversation_turns t ON t.id=f.rowid JOIN conversations c ON c.id=t.conversation_id
 WHERE conversation_turns_fts MATCH ? AND `+eligibleChatSQL+` AND (? OR t.conversation_id=?)
 ORDER BY t.id DESC`, match, all, current)
		if err != nil {
			return nil, fmt.Errorf("search conversation IDs: %w", err)
		}
		defer rows.Close()
		var ids []int64
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				return nil, err
			}
			ids = append(ids, id)
		}
		return ids, rows.Err()
	}
	ids, err := find(strings.Join(words, " AND "))
	if err != nil || len(ids) != 0 || len(words) == 1 {
		return ids, err
	}
	return find(strings.Join(words, " OR "))
}

// ChatChunkRefs maps ranked chunk IDs to live eligible turn IDs.
func ChatChunkRefs(ctx context.Context, db *sql.DB, ids []int64, current string, all bool) (map[int64]int64, error) {
	out := make(map[int64]int64, len(ids))
	for start := 0; start < len(ids); start += 500 {
		part, err := json.Marshal(ids[start:min(start+500, len(ids))])
		if err != nil {
			return nil, err
		}
		rows, err := db.QueryContext(ctx, `SELECT c.id,t.id FROM json_each(?) j
 JOIN content_chunks c ON c.id=j.value JOIN content_items i ON i.id=c.item_id
 JOIN conversation_turns t ON t.id=CAST(i.ref AS INTEGER) AND CAST(t.id AS TEXT)=i.ref AND t.conversation_id=i.thread
 JOIN conversations conv ON conv.id=t.conversation_id
 WHERE i.kind='chat' AND `+eligibleChatSQL+` AND (? OR t.conversation_id=?)`, string(part), all, current)
		if err != nil {
			return nil, fmt.Errorf("read chat chunk references: %w", err)
		}
		for rows.Next() {
			var chunk, turn int64
			if err := rows.Scan(&chunk, &turn); err != nil {
				rows.Close()
				return nil, err
			}
			out[chunk] = turn
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

// ChatTurnThreads maps previously ranked eligible turns to their conversations.
func ChatTurnThreads(ctx context.Context, db *sql.DB, ids []int64, current string, all bool) (map[int64]string, error) {
	out := make(map[int64]string, len(ids))
	for start := 0; start < len(ids); start += 500 {
		part, err := json.Marshal(ids[start:min(start+500, len(ids))])
		if err != nil {
			return nil, err
		}
		rows, err := db.QueryContext(ctx, `SELECT t.id,t.conversation_id FROM json_each(?) j
 JOIN conversation_turns t ON t.id=j.value JOIN conversations c ON c.id=t.conversation_id
 WHERE `+eligibleChatSQL+` AND (? OR t.conversation_id=?)`, string(part), all, current)
		if err != nil {
			return nil, fmt.Errorf("read chat turn threads: %w", err)
		}
		for rows.Next() {
			var id int64
			var thread string
			if err := rows.Scan(&id, &thread); err != nil {
				rows.Close()
				return nil, fmt.Errorf("scan chat turn thread: %w", err)
			}
			out[id] = thread
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, fmt.Errorf("iterate chat turn threads: %w", err)
		}
	}
	return out, nil
}

// ChatHitsByID loads bounded excerpts around matching terms for selected turns.
func ChatHitsByID(ctx context.Context, db *sql.DB, ids []int64, current string, all bool, query string) (map[int64]SearchHit, error) {
	out := make(map[int64]SearchHit, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	words := ftsTerms(query)
	if len(words) == 0 || len(words) > SearchMaxTerms {
		return nil, errors.New("invalid conversation search terms")
	}
	part, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, `SELECT t.id,t.kind,CASE
 WHEN length(CAST(t.content AS BLOB)) > ? THEN coalesce(
  (SELECT snippet(conversation_turns_fts,0,'','','...',32) FROM conversation_turns_fts
   WHERE rowid=t.id AND conversation_turns_fts MATCH ?),
  (SELECT snippet(conversation_turns_fts,0,'','','...',32) FROM conversation_turns_fts
   WHERE rowid=t.id AND conversation_turns_fts MATCH ?),
  substr(CAST(t.content AS BLOB),1,?))
 ELSE CAST(t.content AS BLOB) END,
 length(CAST(t.content AS BLOB))>?,t.conversation_id,coalesce(c.title,'')
 FROM json_each(?) j JOIN conversation_turns t ON t.id=j.value JOIN conversations c ON c.id=t.conversation_id
 WHERE `+eligibleChatSQL+` AND (? OR t.conversation_id=?)`,
		SearchMaxExcerptBytes, strings.Join(words, " AND "), strings.Join(words, " OR "),
		SearchMaxExcerptBytes+1, SearchMaxExcerptBytes, string(part), all, current)
	if err != nil {
		return nil, fmt.Errorf("read chat hits: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var h SearchHit
		if err := rows.Scan(&h.ID, &h.Kind, &h.Excerpt, &h.Truncated, &h.ConversationID, &h.Title); err != nil {
			return nil, err
		}
		h.Excerpt, h.Truncated = cutText(h.Excerpt, SearchMaxExcerptBytes, h.Truncated)
		out[h.ID] = h
	}
	return out, rows.Err()
}
