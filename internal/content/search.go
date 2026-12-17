// This file is keyword search over content chunks. Words are matched literally
// and all must appear, as in the older results search. Scope is enforced here,
// in the query, so no caller can read another workspace's content by mistake.
package content

import (
	"context"
	"fmt"
	"strings"
	"unicode/utf8"
)

// Scope says which content a search may see.
type Scope struct {
	// Workspace limits the search to this workspace plus global content
	// (items saved with no workspace). Empty means global content only.
	Workspace string
	// Everywhere widens the search to every workspace.
	Everywhere bool
	// Thread, when set, limits the search to one thread.
	Thread string
	// RefPrefixes, when set, limits the search to items whose ref starts with
	// one of them. A source uses it to keep to the items it owns (for example
	// one plugin instance's records). An empty list means no limit.
	RefPrefixes []string
}

// MaxRefPrefixes limits how many prefixes one scope may name.
const MaxRefPrefixes = 64

// Hit is one matching chunk with where it came from.
type Hit struct {
	ItemID int64
	Item   Item
	Number int
	Text   string
	// Score is the keyword rank; lower is a better match.
	Score float64
}

// Search finds chunks that contain every word of the query, best match first.
// kinds, when given, limits the search to those sources. offset and limit page
// the results.
func (s *Store) Search(ctx context.Context, query string, scope Scope, kinds []string, offset, limit int) ([]Hit, error) {
	if !utf8.ValidString(query) || len(query) > MaxQueryBytes || offset < 0 || limit < 1 || limit > MaxPage ||
		len(kinds) > MaxKinds || len(scope.Workspace) > 128 || len(scope.Thread) > 128 {
		return nil, fmt.Errorf("%w: search", ErrInvalid)
	}
	words := strings.Fields(query)
	if len(words) == 0 {
		return nil, fmt.Errorf("%w: search query is empty", ErrInvalid)
	}
	for i, w := range words {
		words[i] = `"` + strings.ReplaceAll(w, `"`, `""`) + `"`
	}
	filter, fargs, err := ScopeFilter(scope, kinds)
	if err != nil {
		return nil, err
	}
	where := append([]string{"content_chunks_fts MATCH ?"}, filter...)
	args := append([]any{strings.Join(words, " AND ")}, fargs...)
	args = append(args, limit, offset)
	rows, err := s.db.QueryContext(ctx, `SELECT i.id, i.kind, i.ref, i.workspace, i.thread, i.title, c.number, c.text, bm25(content_chunks_fts)
		FROM content_chunks_fts f JOIN content_chunks c ON c.id = f.rowid JOIN content_items i ON i.id = c.item_id
		WHERE `+strings.Join(where, " AND ")+` ORDER BY bm25(content_chunks_fts), c.id LIMIT ? OFFSET ?`, args...)
	if err != nil {
		return nil, fmt.Errorf("search content: %w", err)
	}
	defer rows.Close()
	var hits []Hit
	for rows.Next() {
		var h Hit
		if err := rows.Scan(&h.ItemID, &h.Item.Kind, &h.Item.Ref, &h.Item.Workspace, &h.Item.Thread, &h.Item.Title, &h.Number, &h.Text, &h.Score); err != nil {
			return nil, fmt.Errorf("scan hit: %w", err)
		}
		hits = append(hits, h)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate hits: %w", err)
	}
	return hits, nil
}

// ScopeFilter returns SQL conditions (on the items table, aliased "i") and their
// arguments that restrict a query to what a scope and a list of kinds allow.
// Every reader of content, keyword or vector, must build its WHERE clause from
// it so the scope rules exist in one place.
func ScopeFilter(scope Scope, kinds []string) ([]string, []any, error) {
	if len(kinds) > MaxKinds || len(scope.Workspace) > 128 || len(scope.Thread) > 128 || len(scope.RefPrefixes) > MaxRefPrefixes {
		return nil, nil, fmt.Errorf("%w: scope", ErrInvalid)
	}
	var where []string
	var args []any
	if len(scope.RefPrefixes) > 0 {
		// A prefix match is written as a range so the (kind, ref) index serves it.
		ranges := make([]string, len(scope.RefPrefixes))
		for i, p := range scope.RefPrefixes {
			if p == "" || len(p) > 1024 || !utf8.ValidString(p) || p[len(p)-1] >= 0x7f {
				return nil, nil, fmt.Errorf("%w: ref prefix", ErrInvalid)
			}
			ranges[i] = "(i.ref >= ? AND i.ref < ?)"
			args = append(args, p, p[:len(p)-1]+string([]byte{p[len(p)-1] + 1}))
		}
		where = append(where, "("+strings.Join(ranges, " OR ")+")")
	}
	if !scope.Everywhere {
		where = append(where, "(i.workspace = ? OR i.workspace = '')")
		args = append(args, scope.Workspace)
		// Library text is untagged: a file may belong to several workspaces, kept
		// in library_file_workspaces. A file is in scope when it has no tag
		// (global) or a tag for the workspace. This is the one place the content
		// store knows another package's table, so tag changes apply to search at
		// once without rewriting any item.
		where = append(where, `(i.kind <> 'library' OR NOT EXISTS (SELECT 1 FROM library_file_workspaces t WHERE t.file_id = i.ref)
 OR EXISTS (SELECT 1 FROM library_file_workspaces t WHERE t.file_id = i.ref AND t.workspace_id = ?))`)
		args = append(args, scope.Workspace)
	}
	if scope.Thread != "" {
		where = append(where, "i.thread = ?")
		args = append(args, scope.Thread)
	}
	if len(kinds) > 0 {
		marks := make([]string, len(kinds))
		for i, k := range kinds {
			if !kindPattern.MatchString(k) {
				return nil, nil, fmt.Errorf("%w: kind", ErrInvalid)
			}
			marks[i] = "?"
			args = append(args, k)
		}
		where = append(where, "i.kind IN ("+strings.Join(marks, ",")+")")
	}
	return where, args, nil
}

// ChunksByID loads chunks (with their items) by chunk id, for callers that found
// them some other way, such as a vector scan. Ids that no longer exist are
// left out. It applies no scope: the caller must have found the ids with one.
func (s *Store) ChunksByID(ctx context.Context, ids []int64) (map[int64]Hit, error) {
	out := make(map[int64]Hit, len(ids))
	for start := 0; start < len(ids); start += 200 {
		part := ids[start:min(start+200, len(ids))]
		marks := strings.TrimSuffix(strings.Repeat("?,", len(part)), ",")
		args := make([]any, len(part))
		for i, id := range part {
			args[i] = id
		}
		rows, err := s.db.QueryContext(ctx, `SELECT c.id, i.id, i.kind, i.ref, i.workspace, i.thread, i.title, c.number, c.text
			FROM content_chunks c JOIN content_items i ON i.id = c.item_id WHERE c.id IN (`+marks+`)`, args...)
		if err != nil {
			return nil, fmt.Errorf("load chunks: %w", err)
		}
		for rows.Next() {
			var id int64
			var h Hit
			if err := rows.Scan(&id, &h.ItemID, &h.Item.Kind, &h.Item.Ref, &h.Item.Workspace, &h.Item.Thread, &h.Item.Title, &h.Number, &h.Text); err != nil {
				rows.Close()
				return nil, fmt.Errorf("scan chunk: %w", err)
			}
			out[id] = h
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, fmt.Errorf("iterate chunks: %w", err)
		}
	}
	return out, nil
}
