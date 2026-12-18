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

	"falco/internal/content"
)

// Hit is one found chunk. Via says how it was found: "keyword", "meaning" or
// "both". Score is only for ordering; bigger is better.
type Hit struct {
	ItemID int64
	Item   content.Item
	Number int
	Text   string
	Via    string
	Score  float64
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

// SearchMode finds chunks for a question. kinds limits the sources; offset and
// limit page the list (limit at most content.MaxPage). When meaning is asked
// for but cannot be used, keyword results are returned with a note.
func (s *Service) SearchMode(ctx context.Context, query string, scope content.Scope, kinds []string, offset, limit int, mode string) (Page, error) {
	if mode == "" {
		mode = ModeAuto
	}
	if mode != ModeAuto && mode != ModeKeyword && mode != ModeMeaning && mode != ModeHybrid {
		return Page{}, fmt.Errorf("%w: search mode", content.ErrInvalid)
	}
	if offset < 0 || limit < 1 || limit > content.MaxPage || offset+limit+1 > 4*content.MaxPage {
		return Page{}, fmt.Errorf("%w: page", content.ErrInvalid)
	}
	depth := min(content.MaxPage, max(50, offset+limit+1))
	var vec []Hit
	var note string
	if mode != ModeKeyword {
		vec, note = s.meaning(ctx, query, scope, kinds, depth)
	}
	var kw []content.Hit
	// Auto and meaning skip the keyword scan when vectors answered.
	if mode == ModeKeyword || mode == ModeHybrid || vec == nil {
		var err error
		if kw, err = s.content.Search(ctx, query, scope, kinds, 0, depth); err != nil {
			return Page{}, err
		}
	}

	type key struct {
		item int64
		num  int
	}
	merged := map[key]*Hit{}
	add := func(h Hit, rank int, via string) {
		k := key{h.ItemID, h.Number}
		if cur, ok := merged[k]; ok {
			cur.Score += 1 / float64(rrfK+rank)
			cur.Via = "both"
			return
		}
		h.Via, h.Score = via, 1/float64(rrfK+rank)
		merged[k] = &h
	}
	for i, h := range kw {
		add(Hit{ItemID: h.ItemID, Item: h.Item, Number: h.Number, Text: h.Text}, i+1, "keyword")
	}
	for i, h := range vec {
		add(h, i+1, "meaning")
	}
	all := make([]Hit, 0, len(merged))
	for _, h := range merged {
		all = append(all, *h)
	}
	sort.Slice(all, func(i, j int) bool {
		if all[i].Score != all[j].Score {
			return all[i].Score > all[j].Score
		}
		if all[i].ItemID != all[j].ItemID {
			return all[i].ItemID < all[j].ItemID
		}
		return all[i].Number < all[j].Number
	})
	page := Page{Mode: "keyword", Note: note}
	switch {
	case vec != nil && mode == ModeHybrid:
		page.Mode = ModeHybrid
	case vec != nil:
		page.Mode = ModeMeaning
	}
	if offset < len(all) {
		page.Hits = all[offset:min(len(all), offset+limit)]
	}
	page.More = len(all) > offset+limit
	return page, nil
}

// meaning returns the best chunks by vector similarity, or nil and a note when
// meaning search cannot be used right now. It never fails the whole search.
func (s *Service) meaning(ctx context.Context, query string, scope content.Scope, kinds []string, depth int) ([]Hit, string) {
	st, err := readSettings(ctx, s.db)
	if err != nil || !st.Enabled {
		return nil, ""
	}
	act, err := s.activate(ctx, st)
	if err != nil {
		if st.UsesProvider() {
			return nil, unavailable
		}
		return nil, "the embedding model or engine is not installed"
	}
	filter, fargs, err := content.ScopeFilter(scope, kinds)
	if err != nil {
		return nil, ""
	}
	tag, dims := st.Active()
	where := append([]string{"v.model = ?", "v.dims = ?"}, filter...)
	args := append([]any{tag, dims}, fargs...)
	var have int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM (SELECT 1 FROM content_vectors v JOIN content_chunks c ON c.id = v.chunk_id
		JOIN content_items i ON i.id = c.item_id WHERE `+strings.Join(where, " AND ")+` LIMIT 1)`, args...).Scan(&have); err != nil || have == 0 {
		return nil, ""
	}
	act.prepare(st.Threads)
	raw, err := act.emb.Embed(ctx, []string{act.query(query)})
	if err != nil || len(raw) != 1 {
		return nil, unavailable
	}
	q, err := fitVector(raw[0], dims, act.provider)
	if err != nil {
		return nil, unavailable
	}
	type scored struct {
		id    int64
		score float32
	}
	// A chunk has one vector per piece; it scores as its best piece.
	best := map[int64]float32{}
	var top []scored
	trim := func() {
		top = top[:0]
		for id, sc := range best {
			top = append(top, scored{id, sc})
		}
		sort.Slice(top, func(i, j int) bool {
			if top[i].score != top[j].score {
				return top[i].score > top[j].score
			}
			return top[i].id < top[j].id
		})
	}
	rows, err := s.db.QueryContext(ctx, `SELECT v.chunk_id, v.vec FROM content_vectors v JOIN content_chunks c ON c.id = v.chunk_id
		JOIN content_items i ON i.id = c.item_id WHERE `+strings.Join(where, " AND "), args...)
	if err != nil {
		return nil, unavailable
	}
	for rows.Next() {
		var id int64
		var blob []byte
		if err := rows.Scan(&id, &blob); err != nil {
			rows.Close()
			return nil, unavailable
		}
		v, err := Unpack(blob)
		if err != nil || len(v) != len(q) {
			continue
		}
		if sc := Dot(q, v); sc > best[id] || !has(best, id) {
			best[id] = sc
		}
		// Keep memory bounded on a big index: trim to the best few hundred now and then.
		if len(best) >= 4*depth+1024 {
			trim()
			best = map[int64]float32{}
			for _, t := range top[:min(len(top), depth)] {
				best[t.id] = t.score
			}
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, unavailable
	}
	trim()
	top = top[:min(len(top), depth)]
	ids := make([]int64, len(top))
	for i, t := range top {
		ids[i] = t.id
	}
	chunks, err := s.content.ChunksByID(ctx, ids)
	if err != nil {
		return nil, unavailable
	}
	out := []Hit{}
	for _, t := range top {
		if h, ok := chunks[t.id]; ok {
			out = append(out, Hit{ItemID: h.ItemID, Item: h.Item, Number: h.Number, Text: h.Text})
		}
	}
	return out, ""
}

// Meaning search states, as MeaningStatus reports them.
const (
	MeaningOff      = "off"
	MeaningBuilding = "building"
	MeaningReady    = "ready"
)

// MeaningStatus is a short answer to "can search use meaning right now?".
// State is off (embeddings are switched off), building (some chunks still wait
// for their vectors, so meaning search is partial) or ready. Pending is the
// number of chunks still waiting.
type MeaningStatus struct {
	State   string `json:"state"`
	Pending int    `json:"pending,omitempty"`
}

// MeaningStatus reads the settings and the pending count, which is one cheap
// query. A failed read reports off, because then meaning search is not used.
func (s *Service) MeaningStatus(ctx context.Context) MeaningStatus {
	st, err := readSettings(ctx, s.db)
	if err != nil || !st.Enabled {
		return MeaningStatus{State: MeaningOff}
	}
	counts, err := s.Counts(ctx)
	if err != nil {
		return MeaningStatus{State: MeaningOff}
	}
	if counts.Pending > 0 || st.Reindexing {
		return MeaningStatus{State: MeaningBuilding, Pending: counts.Pending}
	}
	return MeaningStatus{State: MeaningReady}
}

// has reports whether the map holds a score for id (a score can be negative or zero).
func has(m map[int64]float32, id int64) bool { _, ok := m[id]; return ok }
