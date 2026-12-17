// This file decides how large a model's context window is. Pruning, chunk
// reads and result sizes all depend on it, so a wrong value (for example the
// small fallback used for a 1M-token model) makes the agent re-read its own
// results in circles. The order is: the user's own value, the provider's list,
// the public reference list, and only then "unknown". A near match is trusted
// only when every near match agrees on the size; otherwise the user chooses.
package inference

import (
	"encoding/json"
	"slices"
)

// Where a window figure came from.
const (
	WindowOverride  = "override"  // saved by the user for this model
	WindowProvider  = "provider"  // reported by the configured provider
	WindowReference = "reference" // exact entry in the public reference list
	WindowGuess     = "guess"     // near matches that all report the same size
	WindowUnknown   = "unknown"   // nothing usable; the caller falls back and warns
)

// maxWindowCandidates bounds the choices shown to the user.
const maxWindowCandidates = 8

// Window is the outcome of a context-window lookup. Tokens is zero when the
// source is WindowUnknown. Candidates lists the near matches the user can pick
// from when they disagree about the size (or when there is no exact one).
type Window struct {
	Tokens     int64   `json:"tokens"`
	Source     string  `json:"source"`
	MatchedID  string  `json:"matched_id,omitempty"`
	Candidates []Model `json:"candidates,omitempty"`
}

// ResolveWindow finds the context window for a model name. A positive override
// (saved by the user, to type a value or pick a candidate) always wins, then a
// "context_window" in the model's options JSON. The provider's own list is
// searched before the public one. Neither list is changed and the user's
// provider choice is never touched.
func ResolveWindow(provider, reference []Model, name string, override int64, options json.RawMessage) Window {
	if override > 0 {
		return Window{Tokens: override, Source: WindowOverride}
	}
	var opts struct {
		Window int64 `json:"context_window"`
		Length int64 `json:"context_length"`
	}
	if len(options) > 0 && json.Unmarshal(options, &opts) == nil {
		for _, v := range []int64{opts.Window, opts.Length} {
			if v > 0 && v <= 10_000_000 {
				return Window{Tokens: v, Source: WindowOverride}
			}
		}
	}
	for _, src := range []struct {
		list   []Model
		source string
	}{{provider, WindowProvider}, {reference, WindowReference}} {
		if m, ok := BestMatch(src.list, name); ok && m.Exact && m.Model.ContextLength > 0 {
			return Window{Tokens: m.Model.ContextLength, Source: src.source, MatchedID: m.Model.ID}
		}
	}
	var near []Model
	for _, m := range append(Candidates(provider, name), Candidates(reference, name)...) {
		if m.Model.ContextLength > 0 && !slices.ContainsFunc(near, func(n Model) bool { return n.ID == m.Model.ID }) {
			near = append(near, m.Model)
		}
	}
	if len(near) == 0 {
		return Window{Source: WindowUnknown}
	}
	same := true
	for _, m := range near {
		same = same && m.ContextLength == near[0].ContextLength
	}
	if same {
		return Window{Tokens: near[0].ContextLength, Source: WindowGuess, MatchedID: near[0].ID}
	}
	return Window{Source: WindowUnknown, Candidates: near[:min(len(near), maxWindowCandidates)]}
}
