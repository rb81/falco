// This file builds the worker-facing tool index: a small, size-bounded list of
// approved tools, with full input schemas available only on demand.
package mcpclient

import (
	"context"
	"encoding/json"
	"strings"

	"falco/internal/toolpolicy"
)

const (
	// DefaultIndexBytes bounds the size of one index listing.
	DefaultIndexBytes = 8 << 10
	maxIndexDesc      = 160
)

// IndexEntry is one approved tool in the index. Description is untrusted text.
type IndexEntry struct {
	ServerID    string
	Name        string
	Description string
}

// IndexResult is a bounded listing.
type IndexResult struct {
	Entries []IndexEntry
	// Truncated is true when more approved tools exist than fit the budget.
	Truncated bool
}

// Index lists approved tools of enabled, approved instances.
type Index struct {
	policy   *toolpolicy.Store
	maxBytes int
}

// NewIndex creates an index; maxBytes <= 0 selects DefaultIndexBytes.
func NewIndex(policy *toolpolicy.Store, maxBytes int) *Index {
	if maxBytes <= 0 {
		maxBytes = DefaultIndexBytes
	}
	return &Index{policy: policy, maxBytes: maxBytes}
}

// List returns approved tools (name and a short one-line description) within
// the byte budget. Input schemas are not included; use Schema for those.
func (i *Index) List(ctx context.Context) (IndexResult, error) {
	tools, err := i.policy.LoadApproved(ctx)
	if err != nil {
		return IndexResult{}, err
	}
	var res IndexResult
	used := 0
	for _, t := range tools {
		var def definition
		if json.Unmarshal(t.Definition, &def) != nil {
			continue
		}
		e := IndexEntry{ServerID: t.ServerID, Name: t.Name, Description: shortLine(def.Description, maxIndexDesc)}
		size := len(e.ServerID) + len(e.Name) + len(e.Description) + 4
		if used+size > i.maxBytes {
			res.Truncated = true
			break
		}
		used += size
		res.Entries = append(res.Entries, e)
	}
	return res, nil
}

// Schema returns the input schema of one approved tool.
func (i *Index) Schema(ctx context.Context, serverID, name string) (json.RawMessage, error) {
	tools, err := i.policy.LoadApproved(ctx)
	if err != nil {
		return nil, err
	}
	for _, t := range tools {
		if t.ServerID == serverID && t.Name == name {
			var def definition
			if err := json.Unmarshal(t.Definition, &def); err != nil {
				return nil, ErrMalformed
			}
			return def.InputSchema, nil
		}
	}
	return nil, ErrToolDenied
}

// shortLine reduces text to its first line, collapsed and cut to n runes.
func shortLine(s string, n int) string {
	s = strings.TrimSpace(s)
	if k := strings.IndexAny(s, "\r\n"); k >= 0 {
		s = s[:k]
	}
	s = strings.Join(strings.Fields(s), " ")
	r := []rune(s)
	if len(r) > n {
		return string(r[:n]) + "..."
	}
	return s
}
