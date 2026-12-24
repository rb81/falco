// This file serves the provider endpoints of the model configuration page:
// create, update, delete and list the models of a chat-completions provider.

package web

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"falco/internal/appconfig"
	"falco/internal/inference"
	"falco/internal/plugins"
)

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
	case errors.Is(err, plugins.ErrInvalid), errors.Is(err, plugins.ErrRedactionLimit), errors.Is(err, plugins.ErrOAuth):
		s.fail(w, http.StatusBadRequest, s.errText(err))
	case strings.Contains(err.Error(), "UNIQUE constraint failed"), strings.Contains(err.Error(), "constraint failed"):
		s.fail(w, http.StatusConflict, "an account or plugin instance with this id already exists")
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
	// The display name edits inline on the provider's own page; the id, which
	// roles and worker models are keyed by, never changes.
	if in.Name != "" {
		name, ok := cleanText(in.Name, 100)
		if !ok {
			s.fail(w, http.StatusBadRequest, "the name is not valid")
			return
		}
		if name != cur.Name {
			if err := s.d.Plugins.SetName(r.Context(), id, name); err != nil {
				s.pluginErr(w, err)
				return
			}
		}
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
