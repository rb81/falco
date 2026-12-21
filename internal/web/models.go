// This file serves the model configuration page API: chat-completions
// providers, the orchestrator and worker roles, worker models, the reference
// list and the capability test that must pass before any model
// choice is saved.
package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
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
	// OAuth is set when the instance's plugin uses the core OAuth broker.
	OAuth *oauthStatusView `json:"oauth,omitempty"`
}

// oauthStatusView tells the browser whether an account connects through the
// OAuth broker and whether the connection is stored.
type oauthStatusView struct {
	Available bool `json:"available"`
	Connected bool `json:"connected"`
}

// updateView tells the browser what a waiting plugin update asks for.
type updateView struct {
	Version string   `json:"version"`
	Current string   `json:"current"`
	Adds    []string `json:"adds"`
	// Blocked says why the instance cannot move to the new version, if so.
	Blocked string `json:"blocked,omitempty"`
}

// viewOf converts a stored instance for the browser and adds the update
// waiting for the user's approval, if there is one. Every adapter page uses it,
// so no kind of instance can miss an update.
func (s *Server) viewOf(ctx context.Context, in plugins.Instance) instanceView {
	view := viewInstance(in)
	if pending, err := s.d.Plugins.PendingUpgrade(ctx, in.ID); err == nil && pending != nil {
		adds := pending.Additions
		if adds == nil {
			adds = []string{}
		}
		view.Update = &updateView{Version: pending.Version, Current: pending.Current, Adds: adds, Blocked: pending.Blocked}
	}
	if plugin, err := s.d.Plugins.GetPlugin(ctx, in.PluginID, in.PluginVersion); err == nil && plugin.Meta.OAuth != nil {
		st := s.d.Plugins.OAuthStatusOf(in, plugin)
		view.OAuth = &oauthStatusView{Available: st.Available, Connected: st.Connected}
	}
	return view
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
	Inputs       []string `json:"inputs,omitempty"`
	SortOrder    int      `json:"sort_order,omitempty"`
	Mode         string   `json:"mode,omitempty"`
	Notes        string   `json:"notes,omitempty"`
	Structured   string   `json:"structured,omitempty"`
	// Options are the preset's per-request provider settings (for example the
	// voice of an audio preset), as a JSON object. Only worker presets carry it.
	Options json.RawMessage `json:"options,omitempty"`
	// ModelOutputs are the output types the model list says the model makes
	// (text, image, audio). Only worker presets carry it.
	ModelOutputs []string `json:"model_outputs,omitempty"`
	// BuiltIn marks the general worker, which has no model of its own and
	// follows the chat model. It cannot be edited, only replaced by a preset
	// of the same name.
	BuiltIn bool `json:"built_in,omitempty"`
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
		providers = append(providers, s.viewOf(ctx, in))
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
	wms, err := s.d.Config.AvailableWorkerModels(ctx)
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not load worker models")
		return
	}
	models := make([]roleView, 0, len(wms))
	var reference []inference.Model
	if len(wms) > 1 {
		reference, _ = s.catalogList(ctx)
	}
	for _, wm := range wms {
		if wm.Inherit {
			models = append(models, roleView{Name: wm.Name, Capabilities: wm.Capabilities, Inputs: wm.Inputs, Mode: wm.Mode, Notes: wm.Notes, BuiltIn: true})
			continue
		}
		outputs := describe(inference.ProviderModels(ctx, s.d.Config, wm.InstanceID), reference, wm.Model).Outputs
		models = append(models, roleView{ModelOutputs: outputs, Name: wm.Name, InstanceID: wm.InstanceID, Model: wm.Model,
			Stream: wm.Stream, Capabilities: wm.Capabilities, Inputs: wm.Inputs, SortOrder: wm.SortOrder, Mode: wm.Mode, Notes: wm.Notes, Structured: wm.Structured, Options: wm.Options})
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
