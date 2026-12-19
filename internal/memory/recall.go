// This file finds memories. Three ways, all over active memories that have not
// ended: keyword search (Keyword), meaning search with a keyword fallback (Find),
// and Suggest, which runs on every user message with no model call and returns
// the few memories that may be relevant. Suggestions use a similarity
// threshold, so an unrelated message suggests nothing, and nudge the order by
// weight (at most four places) so a promoted memory never beats a clearly more
// relevant one. Without meaning search the fallback counts shared distinctive
// words; its stop-word list is English only.
package memory

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"falco/internal/content"
)

// DefaultThreshold is the least meaning similarity for a suggestion. Scores
// from the local embedding models are compressed (unrelated text still scores
// 0.4 to 0.7), so a floor alone cannot tell relevant from unrelated. A
// suggestion must also stand out from the other memories by MinLift. Both
// values come from measurements on all three local models; see docs/memory.md.
const DefaultThreshold float32 = 0.60

const (
	// MinLift is how far a score must rise above the mean score of the
	// memories searched, for the same message.
	MinLift float32 = 0.065
	// minForLift is the fewest memories needed for that mean to mean anything.
	minForLift = 4
)

const (
	// maxQueryBytes keeps a query inside the content store's limit.
	maxQueryBytes = 1000
	// prevBytes is how much of the previous assistant turn joins the query.
	prevBytes = 300
	// candidates is how many top matches weight may reorder.
	candidates = 20
	// weightShift is how many places one weight step moves a memory.
	weightShift = 2
	// minSharedWords is the keyword fallback's least number of shared words.
	minSharedWords = 2
)

// Scored is a memory with its relevance. Score is a similarity for meaning
// search and a count of shared words for the keyword fallback.
type Scored struct {
	Memory Memory
	Score  float32
}

// stopwords are ignored by keyword matching and by the "too trivial" test.
var stopwords = func() map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(`a about after again all also am an and any are as at be because been before being but by can could did do does
		doing done for from get got had has have having he her here hers him his how i if in into is it its just let like make me more most my no nor not
		of off ok okay on once only or other our out over own please really same she should so some such than that the their them then there these they
		this those through to too under until up us very was we were what when where which while who whom why will with would yes yeah you your thanks
		thank hello hi hey sure now tell show need want know think going`) {
		m[w] = true
	}
	return m
}()

// tokens returns the distinct lower-case words of a text, without stop words
// and very short words.
func tokens(text string) []string {
	seen := map[string]bool{}
	var out []string
	for _, w := range strings.FieldsFunc(strings.ToLower(text), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		if utf8.RuneCountInString(w) < 3 || stopwords[w] || seen[w] {
			continue
		}
		seen[w] = true
		out = append(out, w)
	}
	return out
}

// loadLive returns every active memory that has not ended.
func (s *Service) loadLive(ctx context.Context) ([]Memory, error) {
	var all []Memory
	for {
		ms, more, err := s.List(ctx, Filter{Status: Active, OnlyLive: true, Limit: MaxPage, Offset: len(all)})
		if err != nil {
			return nil, err
		}
		all = append(all, ms...)
		if !more {
			return all, nil
		}
	}
}

// keyword scores every live memory by the distinctive query words it contains
// and keeps those with at least min shared words.
func (s *Service) keyword(ctx context.Context, query string, min int) ([]Scored, error) {
	q := tokens(query)
	if len(q) == 0 {
		return nil, nil
	}
	live, err := s.loadLive(ctx)
	if err != nil {
		return nil, err
	}
	var out []Scored
	for _, m := range live {
		have := map[string]bool{}
		for _, w := range tokens(m.text()) {
			have[w] = true
		}
		n := 0
		for _, w := range q {
			if have[w] {
				n++
			}
		}
		if n >= min && n >= 1 {
			out = append(out, Scored{m, float32(n)})
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Score != out[j].Score {
			return out[i].Score > out[j].Score
		}
		return out[i].Memory.ID > out[j].Memory.ID
	})
	return out, nil
}

// Keyword finds live memories containing the query's words, best first. A
// single word is enough, unlike the suggestion fallback.
func (s *Service) Keyword(ctx context.Context, query string, limit int) ([]Memory, error) {
	if strings.TrimSpace(query) == "" || len(query) > 200 || limit < 1 || limit > MaxPage {
		return nil, fmt.Errorf("%w: search", ErrInvalid)
	}
	hits, err := s.keyword(ctx, query, 1)
	if err != nil {
		return nil, err
	}
	return scoredMemories(hits, limit), nil
}

// scoredMemories returns up to limit memories from a ranked list.
func scoredMemories(hits []Scored, limit int) []Memory {
	var out []Memory
	for i := 0; i < len(hits) && i < limit; i++ {
		out = append(out, hits[i].Memory)
	}
	return out
}

// byMeaning ranks live memories by meaning. ok is false when meaning search is
// unavailable (so the caller falls back to keywords).
func (s *Service) byMeaning(ctx context.Context, query string) (hits []Scored, ok bool, err error) {
	if s.meaner == nil {
		return nil, false, nil
	}
	ids, scores, _ := s.meaner.MeaningScores(ctx, query, content.Scope{Everywhere: true}, []string{Kind})
	if len(ids) == 0 {
		return nil, false, nil
	}
	chunks, err := s.store.ChunksByID(ctx, ids)
	if err != nil {
		return nil, false, fmt.Errorf("read memory chunks: %w", err)
	}
	best := map[int64]float32{}
	var order []int64
	for _, id := range ids {
		h, found := chunks[id]
		if !found || h.Item.Kind != Kind {
			continue
		}
		var mid int64
		if _, err := fmt.Sscan(h.Item.Ref, &mid); err != nil {
			continue
		}
		sc := scores[id]
		if prev, seen := best[mid]; !seen {
			best[mid] = sc
			order = append(order, mid)
		} else if sc > prev {
			best[mid] = sc
		}
	}
	sort.SliceStable(order, func(i, j int) bool { return best[order[i]] > best[order[j]] })
	live, err := s.loadLive(ctx)
	if err != nil {
		return nil, false, err
	}
	byID := map[int64]Memory{}
	for _, m := range live {
		byID[m.ID] = m
	}
	for _, mid := range order {
		if m, found := byID[mid]; found {
			hits = append(hits, Scored{m, best[mid]})
		}
	}
	return hits, true, nil
}

// Find searches live memories by meaning, falling back to keywords when meaning
// search is unavailable. mode says which was used.
func (s *Service) Find(ctx context.Context, query string, limit int) (found []Memory, mode string, err error) {
	if strings.TrimSpace(query) == "" || len(query) > 400 || limit < 1 || limit > MaxPage {
		return nil, "", fmt.Errorf("%w: search", ErrInvalid)
	}
	hits, ok, err := s.byMeaning(ctx, query)
	if err != nil {
		return nil, "", err
	}
	if ok {
		return scoredMemories(hits, limit), "meaning", nil
	}
	hits, err = s.keyword(ctx, query, 1)
	if err != nil {
		return nil, "", err
	}
	return scoredMemories(hits, limit), "keyword", nil
}

// cut shortens text to at most n bytes without splitting a character.
func cut(text string, n int) string {
	if len(text) <= n {
		return text
	}
	for n > 0 && !utf8.RuneStart(text[n]) {
		n--
	}
	return text[:n]
}

// Suggest returns the memories that may be relevant to the owner's latest
// message, at most the configured number, and keeps them in the
// conversation's cache. It makes no model call. A trivial message, a disabled
// bank, or no match gives nothing. Memories already in the cache are not
// suggested again. prev is the previous assistant turn, which gives short
// replies such as "yes, do that" their context.
func (s *Service) Suggest(ctx context.Context, conv, message, prev string) ([]Scored, error) {
	st, err := s.Settings(ctx)
	if err != nil || !st.Enabled {
		return nil, err
	}
	if len(tokens(message)) < 2 {
		return nil, nil
	}
	gen := s.cache.generation()
	query := strings.TrimSpace(cut(message, maxQueryBytes-prevBytes-1))
	if p := strings.TrimSpace(cut(prev, prevBytes)); p != "" {
		query += " " + p
	}
	query = cut(query, maxQueryBytes)
	hits, ok, err := s.byMeaning(ctx, query)
	if err != nil {
		return nil, err
	}
	if ok {
		// Memories the agent already holds cannot be suggested again, so they
		// must not count towards the mean the others are measured against.
		if conv != "" {
			fresh := hits[:0]
			for _, h := range hits {
				if !s.cache.has(conv, h.Memory.ID) {
					fresh = append(fresh, h)
				}
			}
			hits = fresh
		}
		var sum float32
		for _, h := range hits {
			sum += h.Score
		}
		mean := sum / float32(max(len(hits), 1))
		kept := hits[:0]
		for _, h := range hits {
			if h.Score >= s.Threshold && (len(hits) < minForLift || h.Score-mean >= MinLift) {
				kept = append(kept, h)
			}
		}
		hits = kept
	} else if hits, err = s.keyword(ctx, message, minSharedWords); err != nil {
		return nil, err
	}
	var fresh []Scored
	for _, h := range hits {
		if conv == "" || !s.cache.has(conv, h.Memory.ID) {
			fresh = append(fresh, h)
		}
	}
	if len(fresh) > candidates {
		fresh = fresh[:candidates]
	}
	rank := map[int64]int{}
	for i, h := range fresh {
		rank[h.Memory.ID] = i
	}
	sort.SliceStable(fresh, func(i, j int) bool {
		return rank[fresh[i].Memory.ID]-weightShift*fresh[i].Memory.Weight < rank[fresh[j].Memory.ID]-weightShift*fresh[j].Memory.Weight
	})
	if len(fresh) > st.Suggestions {
		fresh = fresh[:st.Suggestions]
	}
	if conv != "" && len(fresh) > 0 {
		ms := make([]Memory, len(fresh))
		sc := make([]float32, len(fresh))
		for i, h := range fresh {
			ms[i], sc[i] = h.Memory, h.Score
		}
		s.cache.put(conv, ms, sc, gen)
	}
	return fresh, nil
}
