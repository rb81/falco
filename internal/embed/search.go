// This file is search over content: keyword and meaning together. A question is
// turned into a vector and compared with the stored vectors (a plain scan, fine
// up to about 100,000 chunks); the same question also runs as a keyword search;
// the two ranked lists are merged by reciprocal rank, so a chunk that ranks well
// in either list, and best in both, comes first. If embeddings are off, not
// ready, or fail, the answer is the keyword result alone and says so. Scope
// rules come from content.ScopeFilter, the single place that defines them.
package embed

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"

	"falco/internal/content"
)

// Hit is one found chunk. Via says how it was found: "keyword", "meaning" or
// "both". Score is only for ordering; bigger is better.
type Hit struct {
	ItemID int64
	Item   content.Item
	Number int
	Text   string
	// Passage is the piece whose vector scored highest, when meaning was used.
	Passage          string
	PassageTruncated bool
	Via              string
	Score            float64
}

// Page is a page of hits and how they were found.
type Page struct {
	Hits []Hit
	// More is true when later pages exist.
	More bool
	// Mode is "hybrid" (both), "meaning" (vectors only) or "keyword".
	Mode string
	// Note says why meaning was not used, when that is not simply "off".
	Note string
}

// Searcher supplies chunk-level search to source adapters.
type Searcher interface {
	SearchMode(context.Context, string, content.Scope, []string, int, int, string) (Page, error)
}

// SearchItems uses item grouping when the searcher supports it. A searcher
// without grouping can still provide unchanged keyword-only results.
func SearchItems(ctx context.Context, s Searcher, query string, scope content.Scope, kinds []string, offset, limit int, mode string) (Page, error) {
	if mode == ModeKeyword {
		return s.SearchMode(ctx, query, scope, kinds, offset, limit, mode)
	}
	if grouped, ok := s.(interface {
		SearchItemsMode(context.Context, string, content.Scope, []string, int, int, string) (Page, error)
	}); ok {
		return grouped.SearchItemsMode(ctx, query, scope, kinds, offset, limit, mode)
	}
	page, err := s.SearchMode(ctx, query, scope, kinds, offset, limit, mode)
	if err != nil {
		return Page{}, err
	}
	if page.Mode != ModeKeyword {
		return Page{}, fmt.Errorf("meaning search does not support item grouping")
	}
	return page, nil
}

// unavailable is the note given when meaning search fails. It carries no engine
// output; the details are in the status.
const unavailable = "meaning search is unavailable right now; showing keyword results"

// rrfK is the usual smoothing constant of reciprocal rank fusion.
const rrfK = 60

// Search modes. Auto is the default: meaning search when it is ready, else
// keywords. Keyword never runs the embedding engine. Meaning uses only
// vectors. Hybrid always runs both and merges them.
const (
	ModeAuto    = "auto"
	ModeKeyword = "keyword"
	ModeMeaning = "meaning"
	ModeHybrid  = "hybrid"
)

// Search finds chunks with both keywords and meaning merged. See SearchMode.
func (s *Service) Search(ctx context.Context, query string, scope content.Scope, kinds []string, offset, limit int) (Page, error) {
	return s.SearchMode(ctx, query, scope, kinds, offset, limit, ModeHybrid)
}

// MeaningChunkIDs returns the complete meaning ranking without loading text.
// A nil ranking means meaning is unavailable and callers should use keywords.
func (s *Service) MeaningChunkIDs(ctx context.Context, query string, scope content.Scope, kinds []string) ([]int64, string, error) {
	ids, _, note, err := s.MeaningChunkPieces(ctx, query, scope, kinds)
	return ids, note, err
}

// MeaningChunkPieces returns the ranking and winning vector piece for each
// chunk, without loading its text.
func (s *Service) MeaningChunkPieces(ctx context.Context, query string, scope content.Scope, kinds []string) ([]int64, map[int64]int, string, error) {
	if !utf8.ValidString(query) || len(query) > content.MaxQueryBytes || len(strings.Fields(query)) == 0 {
		return nil, nil, "", fmt.Errorf("%w: search query", content.ErrInvalid)
	}
	if _, _, err := content.ScopeFilter(scope, kinds); err != nil {
		return nil, nil, "", err
	}
	ids, pieces, note := s.meaning(ctx, query, scope, kinds)
	return ids, pieces, note, nil
}

// MatchedPiece reconstructs an embedded piece without loading unrelated text.
func MatchedPiece(text string, piece int) (string, bool, error) {
	parts := splitPieces(text, pieceBytes, maxEmbedBytes)
	if piece < 0 || piece >= len(parts) {
		return "", false, fmt.Errorf("invalid embedded piece %d", piece)
	}
	return parts[piece], parts[piece] != text, nil
}

// SearchMode finds chunks for a question. kinds limits the sources; offset and
// limit page the list (limit at most content.MaxPage). When meaning is asked
// for but cannot be used, keyword results are returned with a note.
func (s *Service) SearchMode(ctx context.Context, query string, scope content.Scope, kinds []string, offset, limit int, mode string) (Page, error) {
	return s.searchMode(ctx, query, scope, kinds, offset, limit, mode, false)
}

// SearchItemsMode groups meaning results by item before paging; keyword
// results retain their usual chunk-level behavior.
func (s *Service) SearchItemsMode(ctx context.Context, query string, scope content.Scope, kinds []string, offset, limit int, mode string) (Page, error) {
	return s.searchMode(ctx, query, scope, kinds, offset, limit, mode, true)
}

// searchMode ranks chunks and optionally keeps only the best chunk per item.
func (s *Service) searchMode(ctx context.Context, query string, scope content.Scope, kinds []string, offset, limit int, mode string, items bool) (Page, error) {
	if mode == "" {
		mode = ModeAuto
	}
	if mode != ModeAuto && mode != ModeKeyword && mode != ModeMeaning && mode != ModeHybrid {
		return Page{}, fmt.Errorf("%w: search mode", content.ErrInvalid)
	}
	if offset < 0 || limit < 1 || limit > content.MaxPage {
		return Page{}, fmt.Errorf("%w: page", content.ErrInvalid)
	}
	if !utf8.ValidString(query) || len(query) > content.MaxQueryBytes || len(strings.Fields(query)) == 0 {
		return Page{}, fmt.Errorf("%w: search query", content.ErrInvalid)
	}
	if _, _, err := content.ScopeFilter(scope, kinds); err != nil {
		return Page{}, err
	}
	var vec []int64
	var pieces map[int64]int
	var note string
	if mode != ModeKeyword {
		vec, pieces, note = s.meaning(ctx, query, scope, kinds)
	}
	var kw []int64
	// Auto and meaning skip the keyword scan when vectors answered.
	if mode == ModeKeyword || mode == ModeHybrid || vec == nil {
		var err error
		kw, err = s.content.SearchChunkIDs(ctx, query, scope, kinds)
		if err != nil {
			return Page{}, err
		}
	}

	type ranked struct {
		id    int64
		score float64
		via   string
	}
	// Fuse complete rankings by chunk ID; only the selected page needs text.
	merged := map[int64]*ranked{}
	add := func(id int64, rank int, via string) {
		if cur, ok := merged[id]; ok {
			cur.score += 1 / (float64(rrfK) + float64(rank))
			cur.via = "both"
			return
		}
		merged[id] = &ranked{id: id, via: via, score: 1 / (float64(rrfK) + float64(rank))}
	}
	for i, id := range kw {
		add(id, i+1, "keyword")
	}
	for i, id := range vec {
		add(id, i+1, "meaning")
	}
	all := make([]*ranked, 0, len(merged))
	for _, h := range merged {
		all = append(all, h)
	}
	sort.Slice(all, func(i, j int) bool {
		if all[i].score != all[j].score {
			return all[i].score > all[j].score
		}
		return all[i].id < all[j].id
	})
	if items && vec != nil {
		ids := make([]int64, len(all))
		for i, hit := range all {
			ids[i] = hit.id
		}
		itemIDs, err := s.content.ChunkItemsByID(ctx, ids)
		if err != nil {
			return Page{}, err
		}
		seen := make(map[int64]bool)
		grouped := all[:0]
		for _, hit := range all {
			item, ok := itemIDs[hit.id]
			if !ok || seen[item] {
				continue
			}
			seen[item] = true
			grouped = append(grouped, hit)
		}
		all = grouped
	}
	page := Page{Mode: "keyword", Note: note}
	switch {
	case vec != nil && mode == ModeHybrid:
		page.Mode = ModeHybrid
	case vec != nil:
		page.Mode = ModeMeaning
	}
	if offset < len(all) {
		end := offset + min(limit, len(all)-offset)
		selected := all[offset:end]
		ids := make([]int64, len(selected))
		for i, h := range selected {
			ids[i] = h.id
		}
		chunks, err := s.content.ChunksByID(ctx, ids)
		if err != nil {
			return Page{}, err
		}
		for _, h := range selected {
			if chunk, ok := chunks[h.id]; ok {
				hit := Hit{ItemID: chunk.ItemID, Item: chunk.Item, Number: chunk.Number, Text: chunk.Text, Via: h.via, Score: h.score}
				if piece, ok := pieces[h.id]; ok {
					hit.Passage, hit.PassageTruncated, err = MatchedPiece(chunk.Text, piece)
					if err != nil {
						return Page{}, fmt.Errorf("find meaning passage: %w", err)
					}
				}
				page.Hits = append(page.Hits, hit)
			}
		}
		page.More = end < len(all)
	}
	return page, nil
}

// meaning returns the best chunks by vector similarity, or nil and a note when
// meaning search cannot be used right now. It never fails the whole search.
func (s *Service) meaning(ctx context.Context, query string, scope content.Scope, kinds []string) ([]int64, map[int64]int, string) {
	return s.meaningWith(ctx, query, scope, kinds, nil)
}

// MeaningScores is MeaningChunkIDs with the raw similarity of every ranked
// chunk: the dot product of two unit vectors, about -1 to 1, bigger is closer.
// Callers use it to drop weak matches. A nil ranking means meaning is
// unavailable and callers should use keywords.
func (s *Service) MeaningScores(ctx context.Context, query string, scope content.Scope, kinds []string) ([]int64, map[int64]float32, string) {
	scores := map[int64]float32{}
	ids, _, note := s.meaningWith(ctx, query, scope, kinds, scores)
	return ids, scores, note
}

// meaningWith does the work of meaning. When scores is not nil it also records
// each chunk's similarity there.
func (s *Service) meaningWith(ctx context.Context, query string, scope content.Scope, kinds []string, scores map[int64]float32) ([]int64, map[int64]int, string) {
	st, err := readSettings(ctx, s.db)
	if err != nil || !st.Enabled {
		return nil, nil, ""
	}
	act, err := s.activate(ctx, st)
	if err != nil {
		if st.UsesProvider() {
			return nil, nil, unavailable
		}
		return nil, nil, "the embedding model or engine is not installed"
	}
	filter, fargs, err := content.ScopeFilter(scope, kinds)
	if err != nil {
		return nil, nil, ""
	}
	tag, dims := st.Active()
	where := append([]string{"v.model = ?", "v.dims = ?"}, filter...)
	args := append([]any{tag, dims}, fargs...)
	var have int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM (SELECT 1 FROM content_vectors v JOIN content_chunks c ON c.id = v.chunk_id
		JOIN content_items i ON i.id = c.item_id WHERE `+strings.Join(where, " AND ")+` LIMIT 1)`, args...).Scan(&have); err != nil || have == 0 {
		return nil, nil, ""
	}
	act.prepare(st.Threads)
	raw, err := act.emb.Embed(ctx, []string{act.query(query)})
	if err != nil || len(raw) != 1 {
		return nil, nil, unavailable
	}
	q, err := fitVector(raw[0], dims, act.provider)
	if err != nil {
		return nil, nil, unavailable
	}
	type scored struct {
		id    int64
		score float32
		piece int
	}
	// A chunk has one vector per piece; it scores as its best piece.
	best := map[int64]scored{}
	rows, err := s.db.QueryContext(ctx, `SELECT v.chunk_id, v.piece, v.vec FROM content_vectors v JOIN content_chunks c ON c.id = v.chunk_id
		JOIN content_items i ON i.id = c.item_id WHERE `+strings.Join(where, " AND "), args...)
	if err != nil {
		return nil, nil, unavailable
	}
	for rows.Next() {
		var id int64
		var piece int
		var blob []byte
		if err := rows.Scan(&id, &piece, &blob); err != nil {
			rows.Close()
			return nil, nil, unavailable
		}
		v, err := Unpack(blob)
		if err != nil || len(v) != len(q) {
			continue
		}
		sc := Dot(q, v)
		prev, ok := best[id]
		if !ok || sc > prev.score || (sc == prev.score && piece < prev.piece) {
			best[id] = scored{id: id, score: sc, piece: piece}
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, nil, unavailable
	}
	top := make([]scored, 0, len(best))
	for _, hit := range best {
		top = append(top, hit)
	}
	sort.Slice(top, func(i, j int) bool {
		if top[i].score != top[j].score {
			return top[i].score > top[j].score
		}
		return top[i].id < top[j].id
	})
	ids := make([]int64, len(top))
	pieces := make(map[int64]int, len(top))
	for i, t := range top {
		ids[i] = t.id
		pieces[t.id] = t.piece
		if scores != nil {
			scores[t.id] = t.score
		}
	}
	return ids, pieces, ""
}

// Meaning search states, as MeaningStatus reports them.
const (
	MeaningOff         = "off"
	MeaningBuilding    = "building"
	MeaningReady       = "ready"
	MeaningUnavailable = "unavailable"
)

// MeaningStatus is a short answer to "can search use meaning right now?".
// State is off (embeddings are switched off), building (some chunks still wait
// for their vectors, so meaning search is partial) or ready. Pending is the
// number of chunks still waiting.
type MeaningStatus struct {
	State     string `json:"state"`
	Pending   int    `json:"pending,omitempty"`
	Failed    int    `json:"failed,omitempty"`
	Skipped   int    `json:"skipped,omitempty"`
	Truncated int    `json:"truncated,omitempty"`
}

// MeaningStatus reports coverage and distinguishes read failures from off.
func (s *Service) MeaningStatus(ctx context.Context) MeaningStatus {
	status, err := s.Status(ctx)
	if err != nil {
		return MeaningStatus{State: MeaningUnavailable}
	}
	if !status.Settings.Enabled {
		return MeaningStatus{State: MeaningOff}
	}
	st, counts := status.Settings, status.Counts
	if (st.UsesProvider() && (st.ProviderConsentAt == 0 || st.ProviderConsent != ConsentText || s.prov == nil)) ||
		(!st.UsesProvider() && (!status.ModelReady || !status.EngineReady)) || status.Engine == "error" || status.LastError != "" {
		return MeaningStatus{State: MeaningUnavailable, Pending: counts.Pending + status.ChatPending + status.SourcePending, Failed: counts.Failed + status.ChatFailed + status.SourceFailed, Skipped: counts.Skipped + status.ChatSkipped, Truncated: status.SourceTruncated}
	}
	if counts.Pending > 0 || status.ChatPending > 0 || status.SourcePending > 0 || counts.Failed > 0 || status.ChatFailed > 0 || status.SourceFailed > 0 || counts.Skipped > 0 || status.ChatSkipped > 0 || status.SourceTruncated > 0 || st.Reindexing {
		return MeaningStatus{State: MeaningBuilding, Pending: counts.Pending + status.ChatPending + status.SourcePending, Failed: counts.Failed + status.ChatFailed + status.SourceFailed, Skipped: counts.Skipped + status.ChatSkipped, Truncated: status.SourceTruncated}
	}
	return MeaningStatus{State: MeaningReady}
}
