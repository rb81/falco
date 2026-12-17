// This file serves the model information shown in the chat top bar and the
// model settings: how big the model's context is, what it roughly costs, and
// how much of a conversation's context is in use. Sizes and prices come from
// the reference model list, matched by name, so every figure is an estimate.
package web

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"falco/internal/inference"
	"falco/internal/usage"
)

// catalogTimeout bounds waiting for the reference model list on these screens. It is
// generous because the first download of the list is about a megabyte.
const catalogTimeout = 20 * time.Second

// usageRoutes registers the model information endpoints.
func (s *Server) usageRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/model-info", s.modelInfo)
	m.HandleFunc("PUT /api/models/context-window", s.putContextWindow)
	m.HandleFunc("GET /api/conversations/{id}/usage", s.conversationUsage)
	m.HandleFunc("GET /api/workers/{id}/usage", s.workerUsage)
	m.HandleFunc("GET /api/usage", s.usageOverview)
	m.HandleFunc("GET /api/places", s.places)
}

// info is what is known about one model name. Prices are US dollars per
// million tokens. Matched is false when the list has no close entry.
type info struct {
	Model     string `json:"model"`
	Matched   bool   `json:"matched"`
	MatchedID string `json:"matched_id,omitempty"`
	Exact     bool   `json:"exact,omitempty"`
	// FromProvider is true when the provider's own list supplied the figures.
	FromProvider  bool    `json:"from_provider,omitempty"`
	ContextLength int64   `json:"context_length,omitempty"`
	InputPerM     float64 `json:"input_per_million,omitempty"`
	OutputPerM    float64 `json:"output_per_million,omitempty"`
	// Features is set only when the list says what the model supports.
	Features *features `json:"features,omitempty"`
	// Outputs are the kinds of output the model makes (text, image, audio), when the list says.
	Outputs []string `json:"outputs,omitempty"`
	// Window says how large the context window is taken to be, where that came
	// from, and (when the sources disagree) the models the user can choose from.
	// It is set only when a provider is named.
	Window *inference.Window `json:"window,omitempty"`
	// Unavailable is true when the list could not be loaded at all, so "no
	// match" would be a wrong thing to tell the user.
	Unavailable bool `json:"unavailable,omitempty"`
	// NeedsUpdate is true when no provider plugin in use can fetch a fresh
	// list; updating the provider (Settings, Models) fixes that.
	NeedsUpdate bool `json:"needs_update,omitempty"`
}

// features are the abilities the reference list shows for a model. They guide the
// model picker; the pre-save test remains the real check.
type features struct {
	Tools      bool `json:"tools"`
	Structured bool `json:"structured_output"`
	Reasoning  bool `json:"reasoning"`
	Images     bool `json:"images"`
}

// catalogList returns the reference model list, from cache when it is fresh. A
// failed refresh falls back to whatever is cached; nil means nothing is known.
// The error says why a refresh failed, so callers can tell "no list" from
// "model not in the list".
func (s *Server) catalogList(ctx context.Context) ([]inference.Model, error) {
	if s.d.Catalog == nil {
		return nil, errors.New("model list is not configured")
	}
	ctx, cancel := context.WithTimeout(ctx, catalogTimeout)
	defer cancel()
	return s.d.Catalog.Suggestions(ctx)
}

// describe finds one model name's facts: the provider's own list first, then
// the public reference list for whatever the provider did not say.
func describe(provider, reference []inference.Model, name string) info {
	out := info{Model: name}
	m, ok := inference.Lookup(provider, reference, name)
	if !ok {
		return out
	}
	out.Matched, out.MatchedID, out.Exact, out.FromProvider = true, m.Model.ID, m.Exact, m.FromProvider
	out.ContextLength = m.Model.ContextLength
	out.Outputs = m.Model.Outputs
	out.InputPerM = m.Model.PromptPrice * 1e6
	out.OutputPerM = m.Model.CompletionPrice * 1e6
	if m.Model.Known() {
		f := &features{Tools: m.Model.Has("tools"), Structured: m.Model.Has("structured_outputs") || m.Model.Has("response_format"), Reasoning: m.Model.Has("reasoning")}
		for _, in := range m.Model.Inputs {
			f.Images = f.Images || in == "image"
		}
		out.Features = f
	}
	return out
}

// modelInfo answers for a model name given as ?model=.
func (s *Server) modelInfo(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(r.URL.Query().Get("model"))
	if name == "" || len(name) > maxModelBytes {
		s.fail(w, http.StatusBadRequest, "give a model name")
		return
	}
	list, lerr := s.catalogList(r.Context())
	var own []inference.Model
	if id := r.URL.Query().Get("provider"); id != "" {
		own = inference.ProviderModels(r.Context(), s.d.Config, id)
	}
	out := describe(own, list, name)
	if id := r.URL.Query().Get("provider"); id != "" {
		override, _ := s.d.Config.GetContextWindow(r.Context(), id, name)
		w := inference.ResolveWindow(own, list, name, override, nil)
		out.Window = &w
	}
	out.Unavailable = len(list) == 0
	out.NeedsUpdate = errors.Is(lerr, inference.ErrNoReferenceSource)
	s.json(w, http.StatusOK, out)
}

// usageModel is one model's share of a conversation, with an estimated cost
// (null when the model could not be priced).
type usageModel struct {
	info
	Calls  int64    `json:"calls"`
	Input  int64    `json:"input_tokens"`
	Output int64    `json:"output_tokens"`
	Cost   *float64 `json:"cost_usd"`
}

// conversationUsage reports tokens and estimated cost for the agent and all
// of its workers together. The context figures are the agent's own.
func (s *Server) conversationUsage(w http.ResponseWriter, r *http.Request) {
	id, ok := s.convID(w, r)
	if !ok {
		return
	}
	s.usageReply(w, r, func(ctx context.Context) (usage.Summary, error) { return s.d.Usage.Conversation(ctx, id) })
}

// workerUsage reports one worker's own tokens, cost and context fill.
func (s *Server) workerUsage(w http.ResponseWriter, r *http.Request) {
	id, ok := s.workerID(w, r)
	if !ok {
		return
	}
	s.usageReply(w, r, func(ctx context.Context) (usage.Summary, error) { return s.d.Usage.Worker(ctx, id) })
}

// usageReply prices a usage summary with the model list and writes it.
func (s *Server) usageReply(w http.ResponseWriter, r *http.Request, read func(context.Context) (usage.Summary, error)) {
	out := map[string]any{"models": []usageModel{}, "total_cost_usd": nil, "context_used": 0, "context_limit": 0}
	if s.d.Usage == nil {
		s.json(w, http.StatusOK, out)
		return
	}
	sum, err := read(r.Context())
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not read usage")
		return
	}
	list, _ := s.catalogList(r.Context())
	own := s.allProviderModels(r.Context())
	models, total, priced := priceModels(sum.Models, own, list)
	out["models"] = models
	if priced {
		out["total_cost_usd"] = total
	}
	out["context_used"] = sum.LastInput
	if sum.LastModel != "" {
		out["context_limit"] = describe(own, list, sum.LastModel).ContextLength
	}
	s.json(w, http.StatusOK, out)
}

// allProviderModels gathers what every provider reported. Usage is recorded by
// model name only, so the first provider listing a name exactly speaks for it.
func (s *Server) allProviderModels(ctx context.Context) []inference.Model {
	if s.d.Plugins == nil {
		return nil
	}
	list, err := s.instancesOfAdapter(ctx, "inference")
	if err != nil {
		return nil
	}
	var out []inference.Model
	for _, in := range list {
		out = append(out, inference.ProviderModels(ctx, s.d.Config, in.ID)...)
	}
	return out
}

// putContextWindow saves the context size the user chose for one model on one
// provider, or clears it when tokens is zero. It changes only this metadata,
// never the provider or model in use.
func (s *Server) putContextWindow(w http.ResponseWriter, r *http.Request) {
	var in struct {
		InstanceID string `json:"instance_id"`
		Model      string `json:"model"`
		Tokens     int64  `json:"tokens"`
	}
	if !s.readJSON(w, r, &in) {
		return
	}
	if in.Tokens < 0 || in.Tokens > 10_000_000 || (in.Tokens > 0 && in.Tokens < 1024) {
		s.fail(w, http.StatusBadRequest, "the context size must be between 1,024 and 10,000,000 tokens, or 0 to look it up again")
		return
	}
	if err := s.d.Config.SetContextWindow(r.Context(), in.InstanceID, strings.TrimSpace(in.Model), in.Tokens); err != nil {
		s.fail(w, http.StatusBadRequest, "could not save the context size; check the provider and model")
		return
	}
	s.json(w, http.StatusOK, map[string]any{"saved": true})
}
