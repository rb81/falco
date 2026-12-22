// This file implements the help center's two read operations — keyword search
// over the bundled help files and line-paged reading of one file — shared by
// the chat agent (search area "help" + read_help) and by workers (the
// search_help and read_help core tools). Only IDs under Prefix are ever
// searched or read, so plugin skills stay out of the help center. Help text
// is bundled reference data, never instructions.
package help

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"falco/internal/content"
	"falco/internal/skills"
)

// Search limits, matching the chat agent's search tool.
const (
	// MaxQueryBytes caps one help search query.
	MaxQueryBytes = 1024
	// MaxSearchHits caps one help search result list.
	MaxSearchHits = 20
	// DefaultReadLines is the default page size of Read.
	DefaultReadLines = 50
	// MaxReadLines bounds one Read page (the published schema maximum).
	MaxReadLines = 200
)

// Hit is one help-file search hit: the file ID, its title (the first "# "
// heading, or the ID) and the matching lines.
type Hit struct {
	ID    string
	Title string
	Lines []string
}

// Line is one numbered line of a help file.
type Line struct {
	Line int    `json:"line"`
	Text string `json:"text"`
}

// Page is one line range of a help file.
type Page struct {
	ID         string
	TotalLines int
	Start      int
	Lines      []Line
}

// Search keyword-searches the bundled help files in the skills store: a file
// matches when every query word appears somewhere in it (case-insensitive),
// and its excerpt lines are those containing any query word. Files rank by
// matching-line count then ID; at most limit hits are returned, with more
// reporting whether further hits exist. The query is plain words; its syntax
// is never interpreted.
func Search(ctx context.Context, s *skills.Store, query string, limit int) (hits []Hit, more bool, err error) {
	if s == nil {
		return nil, false, errors.New("the help center is not configured")
	}
	if len(query) > MaxQueryBytes {
		return nil, false, fmt.Errorf("help query is over %d bytes", MaxQueryBytes)
	}
	if limit < 1 || limit > MaxSearchHits {
		return nil, false, fmt.Errorf("help limit is 1 to %d", MaxSearchHits)
	}
	words := strings.Fields(strings.ToLower(query))
	if len(words) == 0 {
		return nil, false, errors.New("help query needs at least one word")
	}
	list, err := s.List(ctx)
	if err != nil {
		return nil, false, err
	}
	type match struct {
		id    string
		title string
		lines []string
	}
	var matches []match
	for _, skill := range list {
		if !strings.HasPrefix(skill.Core.ID, Prefix) {
			continue
		}
		text := strings.ToLower(skill.Core.Text)
		all := true
		for _, word := range words {
			if !strings.Contains(text, word) {
				all = false
				break
			}
		}
		if !all {
			continue
		}
		var lines []string
		for _, line := range strings.Split(skill.Core.Text, "\n") {
			lower := strings.ToLower(line)
			for _, word := range words {
				if strings.Contains(lower, word) {
					lines = append(lines, line)
					break
				}
			}
		}
		matches = append(matches, match{id: skill.Core.ID, title: title(skill.Core.ID, skill.Core.Text), lines: lines})
	}
	sort.Slice(matches, func(i, j int) bool {
		if len(matches[i].lines) != len(matches[j].lines) {
			return len(matches[i].lines) > len(matches[j].lines)
		}
		return matches[i].id < matches[j].id
	})
	for _, m := range matches {
		if len(hits) >= limit {
			more = true
			break
		}
		hits = append(hits, Hit{ID: m.id, Title: m.title, Lines: m.lines})
	}
	return hits, more, nil
}

// ErrNotFound marks a Read for an id that is not a bundled help file: an
// unknown id, or one outside the help/ prefix (a plugin skill). The wrapped
// error keeps the human-readable message naming the id, and callers can match
// the sentinel with errors.Is to report it as plain feedback to the model
// instead of failing a run.
var ErrNotFound = errors.New("help file not found")

// ErrInvalidPage marks a Read whose page arguments do not fit the request or
// the file: an out-of-range start or count, an over-long id, or a start past
// the end of the file. The wrapped error keeps the human-readable message, so
// callers can report it as plain feedback the same way.
var ErrInvalidPage = errors.New("invalid help page")

// Read pages one bundled help file by 1-based lines. Only IDs under Prefix are
// readable; start defaults to 1 and count to DefaultReadLines, bounded by
// MaxReadLines. A missing file is a plain error naming the ID, wrapped with
// ErrNotFound; page arguments outside the file are wrapped with ErrInvalidPage.
func Read(ctx context.Context, s *skills.Store, id string, start, count int) (Page, error) {
	if s == nil {
		return Page{}, errors.New("the help center is not configured")
	}
	if !strings.HasPrefix(id, Prefix) {
		return Page{}, fmt.Errorf("%w: help reads only bundled files under %q, not %q", ErrNotFound, Prefix, id)
	}
	if len(id) > skills.MaxIDBytes {
		return Page{}, fmt.Errorf("%w: help id is over %d bytes", ErrInvalidPage, skills.MaxIDBytes)
	}
	if start == 0 {
		start = 1
	}
	if count == 0 {
		count = DefaultReadLines
	}
	if start < 1 || count < 1 || count > MaxReadLines {
		return Page{}, fmt.Errorf("%w: start is 1-based and count is 1 to %d", ErrInvalidPage, MaxReadLines)
	}
	skill, err := s.Get(ctx, id)
	if errors.Is(err, skills.ErrNotFound) {
		return Page{}, fmt.Errorf("%w: %q; search the help files for the available ids", ErrNotFound, id)
	}
	if err != nil {
		return Page{}, err
	}
	lines := strings.Split(skill.Core.Text, "\n")
	if start > len(lines) {
		return Page{}, fmt.Errorf("%w: help file %q has %d lines; start %d is past the end", ErrInvalidPage, id, len(lines), start)
	}
	end := min(start+count, len(lines)+1)
	page := Page{ID: id, TotalLines: len(lines), Start: start, Lines: make([]Line, 0, end-start)}
	for n := start; n < end; n++ {
		page.Lines = append(page.Lines, Line{Line: n, Text: lines[n-1]})
	}
	return page, nil
}

// MeaningSearcher ranks content chunks by meaning. embed.Service satisfies it.
type MeaningSearcher interface {
	MeaningChunkIDs(ctx context.Context, query string, scope content.Scope, kinds []string) ([]int64, string, error)
}

// SearchAll searches the help center by keywords and, when a meaning searcher
// is given and mode is not "keyword", by meaning over the content store's
// vectorized help chunks. Meaning hits come first in ranked order, then
// keyword hits whose file is not already present. usedMode reports what ran
// (keyword, meaning or hybrid); note explains when meaning was unavailable.
// When meaning ranks no chunk that resolves to a help file, the keyword hits
// are returned and usedMode says keyword, whatever mode was requested.
func SearchAll(ctx context.Context, s *skills.Store, c *content.Store, m MeaningSearcher, query string, limit int, mode string) (hits []Hit, more bool, usedMode, note string, err error) {
	kwHits, kwMore, err := Search(ctx, s, query, limit)
	if err != nil {
		return nil, false, "", "", err
	}
	usedMode = "keyword"
	if mode != "keyword" && m != nil && c != nil {
		chunkIDs, mNote, mErr := m.MeaningChunkIDs(ctx, query, content.Scope{Everywhere: true}, []string{Kind})
		if mErr != nil {
			return nil, false, "", "", mErr
		}
		note = mNote
		if len(chunkIDs) > 0 {
			items, err := c.ChunkItemsByID(ctx, chunkIDs)
			if err != nil {
				return nil, false, "", "", err
			}
			chunks, err := c.ChunksByID(ctx, chunkIDs)
			if err != nil {
				return nil, false, "", "", err
			}
			infos := map[int64]content.Info{}
			meaningSet := map[string]bool{}
			var meaningHits []Hit
			for _, chunkID := range chunkIDs {
				itemID, ok := items[chunkID]
				if !ok {
					continue
				}
				chunk, ok := chunks[chunkID]
				if !ok {
					continue
				}
				info, ok := infos[itemID]
				if !ok {
					info, err = c.Info(ctx, itemID)
					if err != nil {
						return nil, false, "", "", err
					}
					infos[itemID] = info
				}
				id := info.Item.Ref
				if meaningSet[id] {
					continue
				}
				meaningSet[id] = true
				meaningHits = append(meaningHits, Hit{ID: id, Title: info.Item.Title, Lines: []string{chunk.Text}})
				if len(meaningHits) >= limit {
					break
				}
			}
			if len(meaningHits) > 0 {
				// Meaning hits first in ranked order, then keyword hits whose
				// file meaning did not already return.
				merged := meaningHits
				for _, h := range kwHits {
					if !meaningSet[h.ID] {
						merged = append(merged, h)
					}
				}
				usedMode = "hybrid"
				if mode == "meaning" {
					usedMode = "meaning"
					merged = meaningHits
				}
				return merged, kwMore, usedMode, note, nil
			}
			// Vectors ranked chunks but none resolved to a help item, so
			// meaning found nothing usable: fall through to the keyword
			// hits below instead of returning nothing, whatever the mode.
		}
	}
	return kwHits, kwMore, usedMode, note, nil
}

// title takes the help file's first "# " heading line as its title, or the ID
// when the file has none.
func title(id, text string) string {
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "# ") {
			return strings.TrimSpace(line[2:])
		}
	}
	return id
}
