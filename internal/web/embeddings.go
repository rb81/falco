// This file serves the "Search index" settings page: whether search by meaning
// is on, which embedding model is used, how far indexing has got, and the
// actions to download the model, clear the index, rebuild it and retry
// failures. The work itself is done by the core embed service; nothing here
// is reachable by plugins, agents or workers. See docs/embeddings.md.
package web

import (
	"errors"
	"net/http"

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
}

// embedStateJSON is everything the page shows.
type embedStateJSON struct {
	Enabled         bool             `json:"enabled"`
	Paused          bool             `json:"paused"`
	Accelerator     string           `json:"accelerator"`
	Devices         []string         `json:"devices"`
	RunningOn       string           `json:"running_on"`
	GPUHelp         string           `json:"gpu_help"`
	Note            string           `json:"note"`
	Model           string           `json:"model"`
	Dims            int              `json:"dims"`
	Threads         int              `json:"threads"`
	ReindexThreads  int              `json:"reindex_threads"`
	Reindexing      bool             `json:"reindexing"`
	Models          []embedModelJSON `json:"models"`
	Total           int              `json:"total"`
	Done            int              `json:"done"`
	Pending         int              `json:"pending"`
	Skipped         int              `json:"skipped"`
	Failed          int              `json:"failed"`
	Failures        map[string]int   `json:"failures"`
	Engine          string           `json:"engine"`
	EngineReady     bool             `json:"engine_ready"`
	EngineBytes     int64            `json:"engine_bytes"`
	EngineHost      string           `json:"engine_host"`
	EngineManaged   bool             `json:"engine_managed"`
	EngineSupported bool             `json:"engine_supported"`
	Detail          string           `json:"detail"`
	Rate            float64          `json:"rate"`
	ETASeconds      int              `json:"eta_seconds"`
	LastError       string           `json:"last_error"`
	Download        *embedDownload   `json:"download"`
	// MailIndexed and MailTotal count accepted received mail that is searchable
	// and that exists; the gap is what the background backfill still has to do.
	MailIndexed int `json:"mail_indexed"`
	MailTotal   int `json:"mail_total"`
	// Provider is "local" or "remote". The remote fields describe the optional
	// provider; the API key is never returned, only whether one is stored.
	Provider        string   `json:"provider"`
	RemoteURL       string   `json:"remote_url"`
	RemoteModel     string   `json:"remote_model"`
	RemoteDims      int      `json:"remote_dims"`
	RemoteHasKey    bool     `json:"remote_has_key"`
	RemoteConsentAt int64    `json:"remote_consent_at"`
	ConsentText     string   `json:"consent_text"`
	ConsentKinds    []string `json:"consent_kinds"`
}

// embedTestJSON is the answer to a provider test.
type embedTestJSON struct {
	Host      string   `json:"host"`
	Dims      int      `json:"dims"`
	LatencyMS int64    `json:"latency_ms"`
	Chunks    int      `json:"chunks"`
	Tokens    int64    `json:"tokens"`
	Seconds   int      `json:"seconds"`
	Cost      *float64 `json:"cost"`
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
	m.HandleFunc("POST /api/embeddings/remote/test", s.testEmbeddingProvider)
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
		Enabled: st.Settings.Enabled, Paused: st.Settings.Paused, Accelerator: st.Settings.Accelerator, Devices: append([]string{}, st.Hardware.Devices...),
		RunningOn: st.Hardware.RunningOn, GPUHelp: st.Hardware.Help, Note: st.Note, Model: st.Settings.Model, Dims: st.Settings.Dims, Threads: st.Settings.Threads,
		ReindexThreads: st.Settings.ReindexThreads, Reindexing: st.Settings.Reindexing,
		Total: st.Counts.Total, Done: st.Counts.Done, Pending: st.Counts.Pending, Skipped: st.Counts.Skipped, Failed: st.Counts.Failed,
		Failures: failures, Engine: st.Engine, EngineReady: st.EngineReady, EngineSupported: st.EngineSupported, Detail: st.Detail, Rate: st.Rate, ETASeconds: st.ETASeconds, LastError: st.LastError,
		Models: []embedModelJSON{}, Provider: st.Settings.Provider, RemoteURL: st.Settings.RemoteURL, RemoteModel: st.Settings.RemoteModel,
		RemoteDims: st.Settings.RemoteDims, RemoteHasKey: st.RemoteHasKey, RemoteConsentAt: st.Settings.RemoteConsentAt,
		ConsentText: embed.ConsentText, ConsentKinds: embed.ConsentKinds,
	}
	for _, m := range embed.Models() {
		out.Models = append(out.Models, embedModelJSON{ID: m.ID, Name: m.Name, Licence: m.Licence, Bytes: m.Bytes, Dims: m.Dims,
			MemoryMB: m.MemoryMB, Host: m.Host(), Present: s.d.Embed.FileState(m).Present})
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
	var in embed.Update
	var body struct {
		Enabled        *bool   `json:"enabled"`
		Paused         *bool   `json:"paused"`
		Accelerator    *string `json:"accelerator"`
		Model          *string `json:"model"`
		Dims           *int    `json:"dims"`
		Threads        *int    `json:"threads"`
		ReindexThreads *int    `json:"reindex_threads"`
		Provider       *string `json:"provider"`
		Remote         *struct {
			URL     string  `json:"url"`
			Model   string  `json:"model"`
			APIKey  *string `json:"api_key"`
			Consent bool    `json:"consent"`
		} `json:"remote"`
	}
	if !s.readJSON(w, r, &body) {
		return
	}
	in = embed.Update{Enabled: body.Enabled, Paused: body.Paused, Accelerator: body.Accelerator, Model: body.Model, Dims: body.Dims, Threads: body.Threads, ReindexThreads: body.ReindexThreads, Provider: body.Provider}
	if r := body.Remote; r != nil {
		in.Remote = &embed.RemoteUpdate{URL: r.URL, Model: r.Model, APIKey: r.APIKey, Consent: r.Consent}
	}
	if _, err := s.d.Embed.Configure(r.Context(), in); err != nil {
		switch {
		case errors.Is(err, embed.ErrConsent):
			s.fail(w, http.StatusBadRequest, "agree to send text to the provider first")
		case errors.Is(err, embed.ErrNotTested):
			s.fail(w, http.StatusConflict, "test the provider with these exact settings first")
		case errors.Is(err, embed.ErrInvalid):
			s.fail(w, http.StatusBadRequest, "unknown model, vector size, thread count or provider address")
		default:
			s.fail(w, http.StatusInternalServerError, "could not save the settings")
		}
		return
	}
	s.getEmbeddings(w, r)
}

// testEmbeddingProvider tries a provider with a fixed sample (no user content)
// and reports latency, vector size and an estimate for the current index. The
// typed key is used for this one call and not stored.
func (s *Server) testEmbeddingProvider(w http.ResponseWriter, r *http.Request) {
	if s.d.Embed == nil {
		s.fail(w, http.StatusNotFound, "the search index is not available")
		return
	}
	var body struct {
		URL             string  `json:"url"`
		Model           string  `json:"model"`
		APIKey          string  `json:"api_key"`
		PricePerMillion float64 `json:"price_per_million"`
	}
	if !s.readJSON(w, r, &body) {
		return
	}
	res, err := s.d.Embed.TestRemote(r.Context(), embed.TestRequest{URL: body.URL, Model: body.Model, APIKey: body.APIKey, PricePerMillion: body.PricePerMillion})
	if errors.Is(err, embed.ErrInvalid) {
		s.fail(w, http.StatusBadRequest, "enter an https address, a model name and a price of zero or more")
		return
	}
	if err != nil {
		// The messages come from the embed package and never hold the key or the reply.
		s.fail(w, http.StatusBadGateway, "the test failed: "+err.Error())
		return
	}
	s.json(w, http.StatusOK, embedTestJSON{Host: res.Host, Dims: res.Dims, LatencyMS: res.LatencyMS, Chunks: res.Chunks, Tokens: res.Tokens, Seconds: res.Seconds, Cost: res.Cost})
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
