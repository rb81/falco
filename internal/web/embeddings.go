// This file serves the "Search index" settings page: whether search by meaning
// is on, which embedding model is used, how far indexing has got, and the
// actions to download the model, clear the index, rebuild it and retry
// failures. The work itself is done by the core embed service; nothing here
// is reachable by plugins, agents or workers. See docs/embeddings.md.
package web

import (
	"errors"
	"net/http"
	"sort"

	"falco/internal/embed"
	"falco/internal/mailindex"
)

// embedModelJSON describes one model that can be chosen.
type embedModelJSON struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Licence  string `json:"licence"`
	Bytes    int64  `json:"bytes"`
	Dims     []int  `json:"dims"`
	MemoryMB int    `json:"memory_mb"`
	Host     string `json:"host"`
	Present  bool   `json:"present"`
	Note     string `json:"note"`
}

// embedKindJSON is the piece count of one embedding source, named by its
// content kind (help, library, mail, chat, ...).
type embedKindJSON struct {
	Kind    string `json:"kind"`
	Total   int    `json:"total"`
	Done    int    `json:"done"`
	Pending int    `json:"pending"`
	Skipped int    `json:"skipped"`
	Failed  int    `json:"failed"`
}

// embedStateJSON is everything the page shows.
type embedStateJSON struct {
	Enabled        bool             `json:"enabled"`
	Paused         bool             `json:"paused"`
	Model          string           `json:"model"`
	Dims           int              `json:"dims"`
	Threads        int              `json:"threads"`
	ReindexThreads int              `json:"reindex_threads"`
	Reindexing     bool             `json:"reindexing"`
	Models         []embedModelJSON `json:"models"`
	Total          int              `json:"total"`
	Done           int              `json:"done"`
	Pending        int              `json:"pending"`
	Skipped        int              `json:"skipped"`
	Failed         int              `json:"failed"`
	// PiecesByKind breaks the piece counts down by source (content kind), so
	// every embedding source is visible, including the bundled help center.
	// Sorted by kind name to keep the reply deterministic.
	PiecesByKind    []embedKindJSON `json:"pieces_by_kind"`
	Failures        map[string]int  `json:"failures"`
	Engine          string          `json:"engine"`
	EngineReady     bool            `json:"engine_ready"`
	EngineBytes     int64           `json:"engine_bytes"`
	EngineHost      string          `json:"engine_host"`
	EngineManaged   bool            `json:"engine_managed"`
	EngineSupported bool            `json:"engine_supported"`
	Detail          string          `json:"detail"`
	Rate            float64         `json:"rate"`
	ETASeconds      int             `json:"eta_seconds"`
	LastError       string          `json:"last_error"`
	Download        *embedDownload  `json:"download"`
	// MailIndexed and MailTotal count accepted received mail that is searchable
	// and that exists; the gap is what the background backfill still has to do.
	MailIndexed     int `json:"mail_indexed"`
	MailTotal       int `json:"mail_total"`
	ChatPending     int `json:"chat_pending"`
	ChatFailed      int `json:"chat_failed"`
	ChatSkipped     int `json:"chat_skipped"`
	SourcePending   int `json:"source_pending"`
	SourceFailed    int `json:"source_failed"`
	SourceTruncated int `json:"source_truncated"`
	MailFailed      int `json:"mail_failed"`
	// Provider is "local" or "inference". The inference fields name the chosen
	// provider (an inference plugin instance) and its model.
	Provider             string   `json:"provider"`
	ProviderInstance     string   `json:"provider_instance"`
	ProviderModel        string   `json:"provider_model"`
	ProviderDims         int      `json:"provider_dims"`
	ProviderConsentAt    int64    `json:"provider_consent_at"`
	ProviderConsentValid bool     `json:"provider_consent_valid"`
	ConsentText          string   `json:"consent_text"`
	ConsentKinds         []string `json:"consent_kinds"`
}

// embedProviderJSON names one inference provider that can embed.
type embedProviderJSON struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// embedTestJSON is the answer to a provider test.
type embedTestJSON struct {
	Provider  string `json:"provider"`
	Model     string `json:"model"`
	Dims      int    `json:"dims"`
	LatencyMS int64  `json:"latency_ms"`
	Chunks    int    `json:"chunks"`
	Seconds   int    `json:"seconds"`
}

// embedDownload is the progress of the model download, if one ran lately.
type embedDownload struct {
	Model    string `json:"model"`
	Done     int64  `json:"done"`
	Total    int64  `json:"total"`
	Error    string `json:"error"`
	Finished bool   `json:"finished"`
}

// embedRoutes registers the search index endpoints.
func (s *Server) embedRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/embeddings", s.getEmbeddings)
	m.HandleFunc("PUT /api/embeddings", s.putEmbeddings)
	m.HandleFunc("GET /api/embeddings/providers", s.listEmbeddingProviders)
	m.HandleFunc("GET /api/embeddings/providers/{id}/models", s.listEmbeddingProviderModels)
	m.HandleFunc("POST /api/embeddings/provider/test", s.testEmbeddingProvider)
	m.HandleFunc("POST /api/embeddings/download", s.embedAction(func(r *http.Request) error {
		st, err := s.d.Embed.GetSettings(r.Context())
		if err != nil {
			return err
		}
		return s.d.Embed.StartDownload(st.Model)
	}))
	m.HandleFunc("DELETE /api/embeddings/download", s.embedAction(func(*http.Request) error { s.d.Embed.CancelDownload(); return nil }))
	m.HandleFunc("POST /api/embeddings/clear", s.embedAction(func(r *http.Request) error { return s.d.Embed.Clear(r.Context()) }))
	m.HandleFunc("POST /api/embeddings/retry", s.embedAction(func(r *http.Request) error { return s.d.Embed.RetryFailed(r.Context()) }))
}

// piecesByKind turns the per-kind counts into a list sorted by kind name, so
// the page always shows the sources in the same order.
func piecesByKind(byKind map[string]embed.KindCounts) []embedKindJSON {
	kinds := make([]string, 0, len(byKind))
	for k := range byKind {
		kinds = append(kinds, k)
	}
	sort.Strings(kinds)
	out := make([]embedKindJSON, 0, len(kinds))
	for _, k := range kinds {
		c := byKind[k]
		out = append(out, embedKindJSON{Kind: k, Total: c.Total, Done: c.Done, Pending: c.Pending, Skipped: c.Skipped, Failed: c.Failed})
	}
	return out
}

// getEmbeddings reports the whole state of the search index.
func (s *Server) getEmbeddings(w http.ResponseWriter, r *http.Request) {
	if s.d.Embed == nil {
		s.fail(w, http.StatusNotFound, "the search index is not available")
		return
	}
	st, err := s.d.Embed.Status(r.Context())
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not read the search index")
		return
	}
	failures, err := s.d.Embed.FailureReasons(r.Context())
	if err != nil {
		failures = nil
	}
	out := embedStateJSON{
		Enabled: st.Settings.Enabled, Paused: st.Settings.Paused, Model: st.Settings.Model, Dims: st.Settings.Dims, Threads: st.Settings.Threads,
		ReindexThreads: st.Settings.ReindexThreads, Reindexing: st.Settings.Reindexing,
		Total: st.Counts.Total, Done: st.Counts.Done, Pending: st.Counts.Pending, Skipped: st.Counts.Skipped, Failed: st.Counts.Failed,
		PiecesByKind: piecesByKind(st.ByKind),
		Failures:     failures, Engine: st.Engine, EngineReady: st.EngineReady, EngineSupported: st.EngineSupported, Detail: st.Detail, Rate: st.Rate, ETASeconds: st.ETASeconds, LastError: st.LastError,
		Models: []embedModelJSON{}, Provider: st.Settings.Provider, ProviderInstance: st.Settings.ProviderInstance, ProviderModel: st.Settings.ProviderModel,
		ProviderDims: st.Settings.ProviderDims, ProviderConsentAt: st.Settings.ProviderConsentAt,
		ProviderConsentValid: st.Settings.ProviderConsentAt != 0 && st.Settings.ProviderConsent == embed.ConsentText,
		ChatPending:          st.ChatPending, ChatFailed: st.ChatFailed, ChatSkipped: st.ChatSkipped,
		SourcePending: st.SourcePending, SourceFailed: st.SourceFailed, SourceTruncated: st.SourceTruncated,
		MailFailed:  st.MailFailed,
		ConsentText: embed.ConsentText, ConsentKinds: embed.ConsentKinds,
	}
	for _, m := range embed.Models() {
		out.Models = append(out.Models, embedModelJSON{ID: m.ID, Name: m.Name, Licence: m.Licence, Bytes: m.Bytes, Dims: m.Dims,
			MemoryMB: m.MemoryMB, Host: m.Host(), Present: s.d.Embed.FileState(m).Present, Note: m.Note})
	}
	if rt, ok := s.d.Embed.Runtime(); ok {
		out.EngineBytes, out.EngineHost, out.EngineManaged = rt.Bytes, rt.Host(), s.d.Embed.ManagesEngine()
	}
	if s.d.DB != nil {
		out.MailIndexed, out.MailTotal, _ = mailindex.Counts(r.Context(), s.d.DB)
	}
	if d := st.Download; d != nil {
		out.Download = &embedDownload{Model: d.Model, Done: d.Done, Total: d.Total, Error: d.Err, Finished: d.Finished}
	}
	s.json(w, http.StatusOK, out)
}

// putEmbeddings changes the settings. A new model or vector size clears the
// vectors and starts a re-index; the page tells the user before it is sent.
func (s *Server) putEmbeddings(w http.ResponseWriter, r *http.Request) {
	if s.d.Embed == nil {
		s.fail(w, http.StatusNotFound, "the search index is not available")
		return
	}
	var body struct {
		Enabled        *bool   `json:"enabled"`
		Paused         *bool   `json:"paused"`
		Model          *string `json:"model"`
		Dims           *int    `json:"dims"`
		Threads        *int    `json:"threads"`
		ReindexThreads *int    `json:"reindex_threads"`
		Provider       *string `json:"provider"`
		Choice         *struct {
			Instance string `json:"instance"`
			Model    string `json:"model"`
			Consent  bool   `json:"consent"`
		} `json:"choice"`
	}
	if !s.readJSON(w, r, &body) {
		return
	}
	in := embed.Update{Enabled: body.Enabled, Paused: body.Paused, Model: body.Model, Dims: body.Dims, Threads: body.Threads, ReindexThreads: body.ReindexThreads, Provider: body.Provider}
	if c := body.Choice; c != nil {
		in.Choice = &embed.ProviderChoice{Instance: c.Instance, Model: c.Model, Consent: c.Consent}
	}
	if _, err := s.d.Embed.Configure(r.Context(), in); err != nil {
		switch {
		case errors.Is(err, embed.ErrConsent):
			s.fail(w, http.StatusBadRequest, "agree to send text to the provider first")
		case errors.Is(err, embed.ErrNotTested):
			s.fail(w, http.StatusConflict, "test the provider with these exact settings first")
		case errors.Is(err, embed.ErrNoProvider):
			s.fail(w, http.StatusConflict, "no inference provider can embed text")
		case errors.Is(err, embed.ErrInvalid):
			s.fail(w, http.StatusBadRequest, "unknown model, vector size, thread count or provider")
		default:
			s.fail(w, http.StatusInternalServerError, "could not save the settings")
		}
		return
	}
	s.getEmbeddings(w, r)
}

// listEmbeddingProviders names the inference providers that can embed text.
func (s *Server) listEmbeddingProviders(w http.ResponseWriter, r *http.Request) {
	if s.d.Embed == nil {
		s.fail(w, http.StatusNotFound, "the search index is not available")
		return
	}
	list, err := s.d.Embed.Providers(r.Context())
	if err != nil && !errors.Is(err, embed.ErrNoProvider) {
		s.fail(w, http.StatusBadGateway, "could not list the providers")
		return
	}
	out := []embedProviderJSON{}
	for _, p := range list {
		out = append(out, embedProviderJSON{ID: p.ID, Name: p.Name})
	}
	s.json(w, http.StatusOK, out)
}

// listEmbeddingProviderModels lists the embedding models a provider offers. An
// empty list is fine: the page then lets the user type a model name.
func (s *Server) listEmbeddingProviderModels(w http.ResponseWriter, r *http.Request) {
	if s.d.Embed == nil {
		s.fail(w, http.StatusNotFound, "the search index is not available")
		return
	}
	models, err := s.d.Embed.ProviderModels(r.Context(), r.PathValue("id"))
	if errors.Is(err, embed.ErrNoProvider) {
		s.fail(w, http.StatusNotFound, "that provider cannot embed text")
		return
	}
	if err != nil {
		s.fail(w, http.StatusBadGateway, "could not list the provider's models")
		return
	}
	if models == nil {
		models = []string{}
	}
	s.json(w, http.StatusOK, models)
}

// testEmbeddingProvider tries a provider with a fixed sample (no user content)
// and reports latency, vector size and a time estimate for the current index.
func (s *Server) testEmbeddingProvider(w http.ResponseWriter, r *http.Request) {
	if s.d.Embed == nil {
		s.fail(w, http.StatusNotFound, "the search index is not available")
		return
	}
	var body struct {
		Instance string `json:"instance"`
		Model    string `json:"model"`
	}
	if !s.readJSON(w, r, &body) {
		return
	}
	res, err := s.d.Embed.TestProvider(r.Context(), body.Instance, body.Model)
	switch {
	case errors.Is(err, embed.ErrInvalid):
		s.fail(w, http.StatusBadRequest, "choose a provider and a model")
		return
	case errors.Is(err, embed.ErrNoProvider):
		s.fail(w, http.StatusConflict, "no inference provider can embed text")
		return
	case err != nil:
		// The messages come from the embed package and never hold a key or the reply.
		s.fail(w, http.StatusBadGateway, "the test failed: "+err.Error())
		return
	}
	s.json(w, http.StatusOK, embedTestJSON{Provider: res.Provider, Model: res.Model, Dims: res.Dims, LatencyMS: res.LatencyMS, Chunks: res.Chunks, Seconds: res.Seconds})
}

// embedAction wraps an action on the index and answers with the new state.
func (s *Server) embedAction(do func(*http.Request) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.d.Embed == nil {
			s.fail(w, http.StatusNotFound, "the search index is not available")
			return
		}
		if err := do(r); err != nil {
			if errors.Is(err, embed.ErrInvalid) {
				s.fail(w, http.StatusBadRequest, "invalid request")
				return
			}
			s.fail(w, http.StatusConflict, err.Error())
			return
		}
		s.getEmbeddings(w, r)
	}
}
