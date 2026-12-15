// This file serves the model configuration page API: chat-completions
// providers, the orchestrator and worker roles, worker models, the reference
// list and the capability test that must pass before any model
// choice is saved.
package web

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"falco/internal/appconfig"
	"falco/internal/inference"
	"falco/internal/plugins"
)

const (
	// testTimeout bounds one capability test (text plus tool call).
	testTimeout = 2 * time.Minute
	// maxModelBytes bounds a model identifier.
	maxModelBytes = 256
)

// workerModelName limits worker model names to short, plain identifiers.
var workerModelName = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

// modelRoutes registers the model configuration endpoints.
func (s *Server) modelRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/models", s.getModels)
	m.HandleFunc("GET /api/catalog", s.getCatalog)
	m.HandleFunc("POST /api/providers", s.createProvider)
	m.HandleFunc("PUT /api/providers/{id}", s.updateProvider)
	m.HandleFunc("DELETE /api/providers/{id}", s.deleteProvider)
	m.HandleFunc("POST /api/providers/{id}/upgrade", s.upgradeProvider)
	m.HandleFunc("POST /api/providers/{id}/list-models", s.listProviderModels)
	m.HandleFunc("POST /api/models/test", s.testModelEndpoint)
	m.HandleFunc("PUT /api/roles/{role}", s.putRole)
	m.HandleFunc("PUT /api/worker-models/{name}", s.putWorkerModel)
	m.HandleFunc("DELETE /api/worker-models/{name}", s.deleteWorkerModel)
}

// instanceView is the safe description of a plugin instance. Secret values
// are never included, only the names of secrets that are set.
type instanceView struct {
	ID                string         `json:"id"`
	Name              string         `json:"name"`
	PluginID          string         `json:"plugin_id"`
	Enabled           bool           `json:"enabled"`
	Deletable         bool           `json:"deletable"`
	Settings          map[string]any `json:"settings"`
	ConfiguredSecrets []string       `json:"configured_secrets"`
	AllowInsecureHTTP bool           `json:"allow_insecure_http"`
	AllowPrivate      bool           `json:"allow_private_network"`
	// Update is set when a newer version waits for the user's approval.
	Update *updateView `json:"update,omitempty"`
}

// updateView tells the browser what a waiting plugin update asks for.
type updateView struct {
	Version string   `json:"version"`
	Adds    []string `json:"adds"`
}

// viewInstance converts a stored instance for the browser.
func viewInstance(in plugins.Instance) instanceView {
	secrets := in.ConfiguredSecrets
	if secrets == nil {
		secrets = []string{}
	}
	settings := in.Settings
	if settings == nil {
		settings = map[string]any{}
	}
	return instanceView{
		ID: in.ID, Name: in.Name, PluginID: in.PluginID, Enabled: in.Enabled, Deletable: in.Deletable,
		Settings: settings, ConfiguredSecrets: secrets,
		AllowInsecureHTTP: in.ApprovedHTTPInsecure, AllowPrivate: in.ApprovedPrivateNet,
	}
}

// settingView describes one field of the provider form.
type settingView struct {
	Name     string   `json:"name"`
	Label    string   `json:"label"`
	Help     string   `json:"help,omitempty"`
	Type     string   `json:"type"`
	Required bool     `json:"required"`
	Options  []string `json:"options,omitempty"`
	Default  any      `json:"default,omitempty"`
	// Shared settings are copied to a paired plugin's new account.
	Shared bool `json:"shared,omitempty"`
}

// roleView is the saved model of a role or worker model preset.
type roleView struct {
	Name         string   `json:"name,omitempty"`
	InstanceID   string   `json:"instance_id"`
	Model        string   `json:"model"`
	Stream       bool     `json:"stream"`
	Capabilities []string `json:"capabilities,omitempty"`
	SortOrder    int      `json:"sort_order,omitempty"`
	Mode         string   `json:"mode,omitempty"`
	Notes        string   `json:"notes,omitempty"`
	Structured   string   `json:"structured,omitempty"`
}

// getModels returns providers, roles and worker models in one reply.
func (s *Server) getModels(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	list, err := s.instancesOfAdapter(ctx, "inference")
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not load providers")
		return
	}
	providers := []instanceView{}
	for _, in := range list {
		view := viewInstance(in)
		if pending, err := s.d.Plugins.PendingUpgrade(ctx, in.ID); err == nil && pending != nil {
			view.Update = &updateView{Version: pending.Version, Adds: pending.Additions}
		}
		providers = append(providers, view)
	}
	roles := map[string]*roleView{}
	for _, role := range []string{appconfig.RoleOrchestrator, appconfig.RoleWorker, appconfig.RoleGuardian} {
		rm, err := s.d.Config.GetRole(ctx, role)
		switch {
		case err == nil:
			roles[role] = &roleView{InstanceID: rm.InstanceID, Model: rm.Model, Stream: rm.Stream}
		case errors.Is(err, appconfig.ErrNotFound):
			roles[role] = nil
		default:
			s.fail(w, http.StatusInternalServerError, "could not load roles")
			return
		}
	}
	wms, err := s.d.Config.ListWorkerModels(ctx)
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not load worker models")
		return
	}
	models := make([]roleView, 0, len(wms))
	for _, wm := range wms {
		models = append(models, roleView{Name: wm.Name, InstanceID: wm.InstanceID, Model: wm.Model,
			Stream: wm.Stream, Capabilities: wm.Capabilities, SortOrder: wm.SortOrder, Mode: wm.Mode, Notes: wm.Notes, Structured: wm.Structured})
	}
	kinds, err := s.pluginViews(ctx, "inference")
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not load providers")
		return
	}
	s.json(w, http.StatusOK, map[string]any{
		"providers": providers, "plugins": kinds, "roles": roles, "worker_models": models,
	})
}

// getCatalog returns the cached reference model list. A failed refresh is
// reported but never blocks manual model entry.
func (s *Server) getCatalog(w http.ResponseWriter, r *http.Request) {
	if s.d.Catalog == nil {
		s.json(w, http.StatusOK, map[string]any{"models": []inference.Model{}, "error": "catalog unavailable"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	models, err := s.d.Catalog.Suggestions(ctx)
	if models == nil {
		models = []inference.Model{}
	}
	out := map[string]any{"models": models}
	if err != nil {
		out["error"] = "could not refresh the public model list; showing cached names, you can still type a model name"
	}
	s.json(w, http.StatusOK, out)
}

// providerIn is the body of provider create and update requests.
type providerIn struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	PluginID      string `json:"plugin_id"`
	BaseURL       string `json:"base_url"`
	APIKey        string `json:"api_key"`
	ClearAPIKey   bool   `json:"clear_api_key"`
	Approve       bool   `json:"approve"`
	AllowInsecure *bool  `json:"allow_insecure_http"`
	AllowPrivate  *bool  `json:"allow_private_network"`
	Enabled       *bool  `json:"enabled"`
}

// networkNeeds says which explicit approvals a URL requires: plain HTTP, and
// a literal loopback, private or link-local address (or localhost).
func networkNeeds(raw string) (insecure, private bool, err error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil {
		return false, false, errors.New("enter a full http(s) URL")
	}
	insecure = u.Scheme == "http"
	host := u.Hostname()
	if strings.EqualFold(host, "localhost") {
		return insecure, true, nil
	}
	if ip := net.ParseIP(host); ip != nil {
		private = ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsUnspecified()
	}
	return insecure, private, nil
}

// checkApprovals enforces the warn-and-accept rule for risky destinations.
func checkApprovals(raw string, allowInsecure, allowPrivate bool) (string, bool) {
	insecure, private, err := networkNeeds(raw)
	if err != nil {
		return err.Error(), false
	}
	if insecure && !allowInsecure {
		return "this address uses plain http:// and needs your explicit acceptance", false
	}
	if private && !allowPrivate {
		return "this address is local or private and needs your explicit acceptance", false
	}
	return "", true
}

// pluginErr maps plugin store errors to a status and a safe message.
func (s *Server) pluginErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, plugins.ErrNotFound):
		s.fail(w, http.StatusNotFound, "not found")
	case errors.Is(err, plugins.ErrConflict):
		s.fail(w, http.StatusConflict, "conflict: "+s.errText(err))
	case errors.Is(err, plugins.ErrInvalid), errors.Is(err, plugins.ErrRedactionLimit):
		s.fail(w, http.StatusBadRequest, s.errText(err))
	default:
		s.fail(w, http.StatusInternalServerError, "could not save")
	}
}

// createProvider adds an inference provider instance. The inference adapter
// defines the settings base_url and api_key; the plugin is chosen by adapter.
func (s *Server) createProvider(w http.ResponseWriter, r *http.Request) {
	var in providerIn
	if !s.readJSON(w, r, &in) {
		return
	}
	name, ok := cleanText(in.Name, 100)
	if !slug(in.ID) || !ok || !in.Approve {
		s.fail(w, http.StatusBadRequest, "an id (lowercase letters, digits, hyphens), a name and your approval of the destination are required")
		return
	}
	insecure, private := in.AllowInsecure != nil && *in.AllowInsecure, in.AllowPrivate != nil && *in.AllowPrivate
	if msg, ok := checkApprovals(in.BaseURL, insecure, private); !ok {
		s.fail(w, http.StatusBadRequest, msg)
		return
	}
	settings := map[string]any{"base_url": in.BaseURL}
	if in.APIKey != "" {
		settings["api_key"] = in.APIKey
	}
	p, err := s.pluginFor(r.Context(), "inference", in.PluginID)
	if err != nil {
		s.pluginErr(w, err)
		return
	}
	inst, err := s.d.Plugins.CreateInstance(r.Context(), plugins.CreateInstanceInput{
		ID: in.ID, PluginID: p.ID, PluginVersion: p.Version, Name: name, Enabled: true, Deletable: true,
		Settings: settings, ApprovePermissions: true, ApproveHTTPInsecure: insecure, ApprovePrivateNet: private,
	})
	if err != nil {
		s.pluginErr(w, err)
		return
	}
	s.json(w, http.StatusCreated, viewInstance(inst))
}

// updateProvider changes a provider's name, address, key or enabled state.
// The key is write-only: an empty value keeps the stored key.
func (s *Server) updateProvider(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var in providerIn
	if !s.readJSON(w, r, &in) {
		return
	}
	cur, err := s.instanceOf(r.Context(), id, "inference")
	if err != nil {
		s.fail(w, http.StatusNotFound, "not found")
		return
	}
	insecure, private := cur.ApprovedHTTPInsecure, cur.ApprovedPrivateNet
	if in.AllowInsecure != nil {
		insecure = *in.AllowInsecure
	}
	if in.AllowPrivate != nil {
		private = *in.AllowPrivate
	}
	settings := map[string]any{}
	for k, v := range cur.Settings {
		settings[k] = v
	}
	if in.BaseURL != "" {
		settings["base_url"] = in.BaseURL
	}
	base, _ := settings["base_url"].(string)
	if msg, ok := checkApprovals(base, insecure, private); !ok {
		s.fail(w, http.StatusBadRequest, msg)
		return
	}
	if in.APIKey != "" {
		settings["api_key"] = in.APIKey
	}
	var clear []string
	if in.ClearAPIKey {
		clear = []string{"api_key"}
	}
	if _, err := s.d.Plugins.UpdateSettings(r.Context(), id, settings, clear, &insecure, &private); err != nil {
		s.pluginErr(w, err)
		return
	}
	if in.Enabled != nil {
		if err := s.d.Plugins.SetEnabled(r.Context(), id, *in.Enabled); err != nil {
			s.pluginErr(w, err)
			return
		}
	}
	got, err := s.d.Plugins.GetInstance(r.Context(), id)
	if err != nil {
		s.pluginErr(w, err)
		return
	}
	s.json(w, http.StatusOK, viewInstance(got))
}

// deleteProvider removes a provider unless a role or worker model uses it.
func (s *Server) deleteProvider(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	ctx := r.Context()
	for _, role := range []string{appconfig.RoleOrchestrator, appconfig.RoleWorker, appconfig.RoleGuardian} {
		if rm, err := s.d.Config.GetRole(ctx, role); err == nil && rm.InstanceID == id {
			s.fail(w, http.StatusConflict, "this provider is used by the "+role+" role; choose another model first")
			return
		}
	}
	wms, err := s.d.Config.ListWorkerModels(ctx)
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not check use")
		return
	}
	for _, wm := range wms {
		if wm.InstanceID == id {
			s.fail(w, http.StatusConflict, "this provider is used by worker model "+wm.Name)
			return
		}
	}
	if _, err := s.instanceOf(ctx, id, "inference"); err != nil {
		s.fail(w, http.StatusNotFound, "not found")
		return
	}
	if err := s.d.Plugins.DeleteInstance(ctx, id); err != nil {
		s.pluginErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// upgradeProvider moves a provider to its newer plugin version. Sending the
// request is the user's approval of what the update adds, which the page showed first.
func (s *Server) upgradeProvider(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if _, err := s.instanceOf(r.Context(), id, "inference"); err != nil {
		s.fail(w, http.StatusNotFound, "not found")
		return
	}
	if err := s.d.Plugins.ApplyUpgrade(r.Context(), id); err != nil {
		s.pluginErr(w, err)
		return
	}
	got, err := s.instanceOf(r.Context(), id, "inference")
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not load the provider")
		return
	}
	s.json(w, http.StatusOK, viewInstance(got))
}

// listProviderModels asks a provider for its own model list (optional help).
func (s *Server) listProviderModels(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if _, err := s.instanceOf(r.Context(), id, "inference"); err != nil {
		s.fail(w, http.StatusNotFound, "not found")
		return
	}
	client, err := s.d.Resolver.Client(id)
	if err != nil {
		s.fail(w, http.StatusBadRequest, s.errText(err))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	models, err := client.ListModels(ctx)
	if err != nil {
		s.json(w, http.StatusOK, map[string]any{"models": []inference.Model{}, "error": "this provider did not return a model list: " + s.errText(err)})
		return
	}
	// Remember what the provider itself says about its models; it outranks the public list.
	_ = inference.SaveProviderModels(ctx, s.d.Config, id, models) // a failed save only loses a hint
	s.json(w, http.StatusOK, map[string]any{"models": models})
}

// modelIn is the body of a model test or save request.
type modelIn struct {
	InstanceID   string   `json:"instance_id"`
	Model        string   `json:"model"`
	Stream       *bool    `json:"stream"`
	Capabilities []string `json:"capabilities"`
	SortOrder    int      `json:"sort_order"`
	Mode         string   `json:"mode"`
	Notes        string   `json:"notes"`
	Structured   string   `json:"structured"`
	// Force saves a worker preset although the test was refused for billing reasons.
	Force bool `json:"force"`
	// SkipTest saves a worker preset without running the capability test, for
	// slow models (such as deep research) that cannot finish a quick check.
	SkipTest bool `json:"skip_test"`
}

// check validates the fields every model request needs.
func (s *Server) check(w http.ResponseWriter, r *http.Request, in *modelIn) (stream bool, ok bool) {
	model, good := cleanText(in.Model, maxModelBytes)
	if !good || in.InstanceID == "" {
		s.fail(w, http.StatusBadRequest, "choose a provider and enter a model name")
		return false, false
	}
	in.Model = model
	if _, err := s.instanceOf(r.Context(), in.InstanceID, "inference"); err != nil {
		s.fail(w, http.StatusBadRequest, "unknown provider")
		return false, false
	}
	return in.Stream == nil || *in.Stream, true
}

// runTest runs the text and tool-call check, limited to a few at once.
func (s *Server) runTest(ctx context.Context, instanceID, model string, stream, textOnly bool) (inference.TestResult, error) {
	select {
	case s.tests <- struct{}{}:
		defer func() { <-s.tests }()
	default:
		return inference.TestResult{}, errors.New("another model test is running; try again in a moment")
	}
	client, err := s.d.Resolver.Client(instanceID)
	if err != nil {
		return inference.TestResult{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, testTimeout)
	defer cancel()
	return client.Test(ctx, model, inference.TestOptions{Stream: stream, TextOnly: textOnly})
}

// testReply writes a test outcome; ok is false when the choice must not be saved.
func (s *Server) testReply(w http.ResponseWriter, r *http.Request, instanceID, model string, res inference.TestResult, err error, force bool) bool {
	if err != nil {
		s.json(w, http.StatusUnprocessableEntity, map[string]any{"error": "the test could not run: " + s.errText(err), "saved": false})
		return false
	}
	res.Text.Detail = s.redact(res.Text.Detail)
	res.ToolCall.Detail = s.redact(res.ToolCall.Detail)
	if !res.OK {
		// A billing refusal says nothing about the model, so a worker preset may
		// be saved anyway (force) as long as the tool check did not fail.
		billing := billingFailure(res.Text.Detail) && res.ToolCall.Passed
		if force && billing {
			return true
		}
		s.json(w, http.StatusUnprocessableEntity, map[string]any{"error": "the model failed the capability test, so it was not saved", "test": res,
			"hint": s.testHint(r.Context(), instanceID, model, res), "can_save_anyway": billing, "saved": false})
		return false
	}
	return true
}

// billingFailure reports whether a test failure was the provider refusing on
// spending or credit grounds rather than the model misbehaving.
func billingFailure(detail string) bool {
	d := strings.ToLower(detail)
	for _, word := range []string{"spend limit", "credit", "insufficient", "quota", "payment", "billing"} {
		if strings.Contains(d, word) {
			return true
		}
	}
	return false
}

// testHint explains a failed capability test in plain words, using what
// the reference model list says about the model and the provider's own wording. It
// returns an empty string when it has nothing useful to add.
func (s *Server) testHint(ctx context.Context, instanceID, model string, res inference.TestResult) string {
	var hints []string
	list, _ := s.catalogList(ctx)
	if f := describe(inference.ProviderModels(ctx, s.d.Config, instanceID), list, model).Features; f != nil && !f.Tools && !res.ToolCall.Passed {
		hints = append(hints, "This model is listed without tool support. Falco's agent and workers need tools, so it cannot be the agent. It can still be added under Worker models as a one-shot worker, which makes a single request with no tools.")
	}
	text := strings.ToLower(res.Text.Detail)
	switch {
	case strings.Contains(text, "spend limit"):
		hints = append(hints, "The provider reports a spending limit, which this test request cannot cause by itself (it is a short plain-text prompt). Models that charge for each search may reserve their maximum cost up front, so check every limit your provider applies (key, workspace and any guardrail budgets), not only account credit. You can also save the preset without this check.")
	case billingFailure(text):
		hints = append(hints, "The provider refused the request over credit or billing. Add credit or use another key. You can also save the preset without this check.")
	}
	return strings.Join(hints, " ")
}

// testModelEndpoint runs the capability test without saving anything.
func (s *Server) testModelEndpoint(w http.ResponseWriter, r *http.Request) {
	var in modelIn
	if !s.readJSON(w, r, &in) {
		return
	}
	stream, ok := s.check(w, r, &in)
	if !ok {
		return
	}
	res, err := s.runTest(r.Context(), in.InstanceID, in.Model, stream, in.Mode == appconfig.ModeOneShot)
	if err != nil {
		s.testReply(w, r, in.InstanceID, in.Model, res, err, false)
		return
	}
	res.Text.Detail = s.redact(res.Text.Detail)
	res.ToolCall.Detail = s.redact(res.ToolCall.Detail)
	s.json(w, http.StatusOK, map[string]any{"test": res})
}

// putRole tests a model and saves it for a role only if the test passes. A
// failing choice leaves the previous working one in place.
func (s *Server) putRole(w http.ResponseWriter, r *http.Request) {
	role := r.PathValue("role")
	if role != appconfig.RoleOrchestrator && role != appconfig.RoleWorker && role != appconfig.RoleGuardian {
		s.fail(w, http.StatusNotFound, "unknown role")
		return
	}
	var in modelIn
	if !s.readJSON(w, r, &in) {
		return
	}
	stream, ok := s.check(w, r, &in)
	if !ok {
		return
	}
	// The guardian only reads and answers; it never calls tools.
	res, err := s.runTest(r.Context(), in.InstanceID, in.Model, stream, role == appconfig.RoleGuardian)
	if !s.testReply(w, r, in.InstanceID, in.Model, res, err, false) {
		return
	}
	if err := s.d.Config.SetRole(r.Context(), appconfig.RoleModel{Role: role, InstanceID: in.InstanceID, Model: in.Model, Stream: stream}); err != nil {
		s.fail(w, http.StatusBadRequest, "could not save the role")
		return
	}
	s.wakePending(r.Context())
	s.json(w, http.StatusOK, map[string]any{"saved": true, "test": res})
}

// putWorkerModel tests and saves a named worker model preset.
func (s *Server) putWorkerModel(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !workerModelName.MatchString(name) {
		s.fail(w, http.StatusBadRequest, "the name may use letters, digits, dot, underscore and hyphen (up to 64)")
		return
	}
	var in modelIn
	if !s.readJSON(w, r, &in) {
		return
	}
	if in.Mode != "" && in.Mode != appconfig.ModeAgent && in.Mode != appconfig.ModeOneShot {
		s.fail(w, http.StatusBadRequest, "the mode must be agent or one-shot")
		return
	}
	if in.Structured != "" && in.Structured != appconfig.StructuredAuto && in.Structured != appconfig.StructuredOn && in.Structured != appconfig.StructuredOff {
		s.fail(w, http.StatusBadRequest, "structured must be auto, on or off")
		return
	}
	caps := in.Capabilities
	if len(caps) == 0 {
		caps = []string{"text"}
	}
	for _, c := range caps {
		if c != "text" {
			s.fail(w, http.StatusBadRequest, "only the text capability is supported for now")
			return
		}
	}
	stream, ok := s.check(w, r, &in)
	if !ok {
		return
	}
	var res inference.TestResult
	if !in.SkipTest {
		var err error
		res, err = s.runTest(r.Context(), in.InstanceID, in.Model, stream, in.Mode == appconfig.ModeOneShot)
		if !s.testReply(w, r, in.InstanceID, in.Model, res, err, in.Force) {
			return
		}
	}
	wm := appconfig.WorkerModel{Name: name, SortOrder: in.SortOrder, InstanceID: in.InstanceID, Model: in.Model, Capabilities: caps, Stream: stream,
		Mode: in.Mode, Notes: strings.TrimSpace(in.Notes), Structured: in.Structured}
	if err := s.d.Config.PutWorkerModel(r.Context(), wm); err != nil {
		s.fail(w, http.StatusBadRequest, "could not save the worker model")
		return
	}
	s.wakePending(r.Context())
	s.json(w, http.StatusOK, map[string]any{"saved": true, "test": res})
}

// deleteWorkerModel removes a worker model preset.
func (s *Server) deleteWorkerModel(w http.ResponseWriter, r *http.Request) {
	err := s.d.Config.DeleteWorkerModel(r.Context(), r.PathValue("name"))
	switch {
	case err == nil:
		w.WriteHeader(http.StatusNoContent)
	case errors.Is(err, appconfig.ErrNotFound):
		s.fail(w, http.StatusNotFound, "not found")
	default:
		s.fail(w, http.StatusInternalServerError, "could not delete")
	}
}

// wakePending asks the waker to retry conversations that were waiting, for
// example because no model was configured yet.
func (s *Server) wakePending(ctx context.Context) {
	if s.d.Waker == nil {
		return
	}
	ids, err := s.d.Loop.PendingConversations(ctx)
	if err != nil {
		return
	}
	for _, id := range ids {
		s.d.Waker.Wake(id)
	}
}
