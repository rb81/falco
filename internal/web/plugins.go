// This file serves the plugin catalog API and the helpers every adapter page
// uses to find plugins. The web layer never names a plugin: it finds plugins
// by the adapter in their metadata and learns their settings from their
// declared schema. Installing and uninstalling is generic too.
package web

import (
	"context"
	"errors"
	"fmt"
	"html"
	"net/http"

	"falco/internal/pluginmeta"
	"falco/internal/pluginpkg"
	"falco/internal/plugins"
)

// pluginRoutes registers the plugin catalog endpoints.
func (s *Server) pluginRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/plugins", s.getPlugins)
	m.HandleFunc("POST /api/plugins/{id}/install", s.installPlugin)
	m.HandleFunc("DELETE /api/plugins/{id}", s.uninstallPlugin)
	m.HandleFunc("PUT /api/plugins/{id}/enabled", s.setPluginEnabled)
	m.HandleFunc("POST /api/instances/{id}/upgrade", s.upgradeInstance)
	m.HandleFunc("GET /api/instances/{id}/oauth/url", s.oauthURL)
	m.HandleFunc("GET /api/updates", s.getUpdates)
	s.uploadRoutes(m)
}

// oauthURL builds the provider consent URL for an instance whose plugin
// declares an oauth block. The redirect URI is this server's own origin plus
// the fixed callback path, so the login code returns here, never to an
// address the plugin chose. The browser opens the URL; the provider sends it
// back to oauthCallback, which finishes the connection. The response also
// carries the redirect URI so the page can show which address to register
// with the provider.
func (s *Server) oauthURL(w http.ResponseWriter, r *http.Request) {
	redirectURI := s.origin + plugins.OAuthCallbackPath
	u, err := s.d.Plugins.OAuthAuthorizationURL(r.Context(), r.PathValue("id"), redirectURI)
	if err != nil {
		s.pluginErr(w, err)
		return
	}
	s.json(w, http.StatusOK, map[string]any{"url": u, "redirect_uri": redirectURI})
}

// oauthCallback finishes a consent when the provider redirects the browser
// back to this server. The state nonce identifies the pending consent and is
// the only credential the call needs, so the route sits outside the session
// API; checkAuthority still restricts it to the configured host. The code is
// exchanged server-side and the page tells the user to return to Falco.
func (s *Server) oauthCallback(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	state := q.Get("state")
	if msg := q.Get("error"); msg != "" {
		s.d.Plugins.CancelOAuthConsent(r.Context(), state)
		runes := []rune(msg)
		if len(runes) > 120 {
			msg = string(runes[:120]) + "…"
		}
		s.oauthCallbackPage(w, "Sign-in failed", "The provider refused the sign-in ("+msg+"). Start the connection again from the account card.", false)
		return
	}
	if err := s.d.Plugins.ExchangeOAuthCallback(r.Context(), q.Get("code"), state); err != nil {
		s.oauthCallbackPage(w, "Sign-in failed", "The connection could not be finished. Start it again from the account card.", false)
		return
	}
	s.oauthCallbackPage(w, "Account connected", "Return to the Falco tab — it updates on its own — and close this one.", true)
}

// oauthCallbackPage renders the small result page the browser lands on after
// the provider redirect. It uses the shared stylesheet and its classes only:
// the strict content security policy allows no inline script or style, and
// every dynamic value is escaped.
func (s *Server) oauthCallbackPage(w http.ResponseWriter, title, message string, ok bool) {
	class := "notice bad"
	if ok {
		class = "notice ok"
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	fmt.Fprintf(w, `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="color-scheme" content="light dark">
<title>Falco — %s</title>
<link rel="stylesheet" href="/app.css">
</head>
<body>
<main class="page">
<div class="page-head"><div><h1>%s</h1></div></div>
<p class="%s">%s</p>
</main>
</body>
</html>`, html.EscapeString(title), html.EscapeString(title), class, html.EscapeString(message))
}

// upgradeInstance moves any instance, whatever its adapter, to its newer
// plugin version. Sending the request is the user's approval of what the update
// adds, which the page showed first; the body carries the version that was
// reviewed, and the store refuses the apply when the waiting update has moved
// on since the review.
func (s *Server) upgradeInstance(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var in struct {
		Version string `json:"version"`
	}
	if !s.readJSON(w, r, &in) {
		return
	}
	if in.Version == "" {
		s.fail(w, http.StatusBadRequest, "the reviewed version is required")
		return
	}
	if err := s.d.Plugins.ApplyUpgrade(r.Context(), id, in.Version); err != nil {
		s.pluginErr(w, err)
		return
	}
	got, err := s.d.Plugins.GetInstance(r.Context(), id)
	if err != nil {
		s.pluginErr(w, err)
		return
	}
	s.json(w, http.StatusOK, s.viewOf(r.Context(), got))
}

// outdatedView is one instance that has a newer plugin version waiting.
type outdatedView struct {
	ID      string      `json:"id"`
	Name    string      `json:"name"`
	Adapter string      `json:"adapter"`
	Update  *updateView `json:"update"`
}

// getUpdates lists every instance, of any adapter, whose pinned plugin version
// is older than the newest registered one. The settings screen uses it for the
// notice at the top, so no outdated instance goes unseen.
func (s *Server) getUpdates(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	all, err := s.d.Plugins.ListInstances(ctx)
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not load instances")
		return
	}
	out := []outdatedView{}
	for _, in := range all {
		v := s.viewOf(ctx, in)
		if v.Update == nil {
			continue
		}
		p, err := s.d.Plugins.GetPlugin(ctx, in.PluginID, in.PluginVersion)
		if err != nil {
			continue
		}
		out = append(out, outdatedView{ID: in.ID, Name: in.Name, Adapter: p.Adapter, Update: v.Update})
	}
	s.json(w, http.StatusOK, map[string]any{"updates": out})
}

// errChoosePlugin means several plugins fit and the request named none.
var errChoosePlugin = fmt.Errorf("%w: more than one plugin is installed for this; choose one", plugins.ErrInvalid)

// pluginFor returns the plugin to create an instance from. An id picks that
// plugin, which must belong to the adapter. Without an id the adapter's only
// installed plugin is used.
func (s *Server) pluginFor(ctx context.Context, adapter, id string) (plugins.Plugin, error) {
	if id != "" {
		p, err := s.d.Plugins.Latest(ctx, id)
		if err != nil {
			return plugins.Plugin{}, err
		}
		if p.Adapter != adapter {
			return plugins.Plugin{}, plugins.ErrNotFound
		}
		return p, nil
	}
	list, err := s.d.Plugins.ListPlugins(ctx, adapter)
	if err != nil {
		return plugins.Plugin{}, err
	}
	switch len(list) {
	case 0:
		return plugins.Plugin{}, plugins.ErrNotFound
	case 1:
		return list[0], nil
	}
	return plugins.Plugin{}, errChoosePlugin
}

// instanceOf loads an instance and checks its plugin belongs to the adapter.
func (s *Server) instanceOf(ctx context.Context, id, adapter string) (plugins.Instance, error) {
	inst, err := s.d.Plugins.GetInstance(ctx, id)
	if err != nil {
		return plugins.Instance{}, err
	}
	p, err := s.d.Plugins.GetPlugin(ctx, inst.PluginID, inst.PluginVersion)
	if err != nil {
		return plugins.Instance{}, err
	}
	if p.Adapter != adapter {
		return plugins.Instance{}, plugins.ErrNotFound
	}
	return inst, nil
}

// instancesOfAdapter lists the instances whose plugin belongs to the adapter.
func (s *Server) instancesOfAdapter(ctx context.Context, adapter string) ([]plugins.Instance, error) {
	list, err := s.d.Plugins.ListPlugins(ctx, adapter)
	if err != nil {
		return nil, err
	}
	ids := map[string]bool{}
	for _, p := range list {
		ids[p.ID] = true
	}
	all, err := s.d.Plugins.ListInstances(ctx)
	if err != nil {
		return nil, err
	}
	out := []plugins.Instance{}
	for _, in := range all {
		if ids[in.PluginID] {
			out = append(out, in)
		}
	}
	return out, nil
}

// checkDestinations applies the explicit-approval rule (plain http, local or
// private addresses) to every URL setting the plugin declares.
func checkDestinations(meta pluginmeta.Metadata, settings map[string]any, insecure, private bool) (string, bool) {
	for _, st := range meta.Settings {
		if st.Type != "url" {
			continue
		}
		if v, _ := settings[st.Name].(string); v != "" {
			if msg, ok := checkApprovals(v, insecure, private); !ok {
				return msg, false
			}
		}
	}
	return "", true
}

// settingViews converts a plugin's declared settings for the browser.
func settingViews(meta pluginmeta.Metadata) []settingView {
	out := make([]settingView, 0, len(meta.Settings))
	for _, st := range meta.Settings {
		v := settingView{Name: st.Name, Label: st.Label, Help: st.Help, Type: st.Type, Required: st.Required, Options: st.Options, Shared: st.Shared}
		if st.Default.Kind != 0 {
			_ = st.Default.Decode(&v.Default)
		}
		out = append(out, v)
	}
	return out
}

// pluginView is one plugin for the catalog and for adapter pages.
type pluginView struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Version   string `json:"version"`
	Adapter   string `json:"adapter"`
	Purpose   string `json:"purpose"`
	Installed bool   `json:"installed"`
	// Enabled is the plugin's own switch (installed plugins only). When it is off
	// every account of the plugin is off, whatever the account's own switch says.
	Enabled bool `json:"enabled"`
	// Protected plugins are required: installed on every start and not removable.
	Protected bool `json:"protected"`
	// Official plugins ship with Falco or install from the official store.
	// Others were added by the user.
	Official bool `json:"official"`
	// Origin names where the plugin came from: "bundled" (ships with Falco),
	// "registry" (official plugin store) or "user" (added by the user).
	Origin    string `json:"origin,omitempty"`
	Author    string `json:"author,omitempty"`
	AuthorURL string `json:"author_url,omitempty"`
	Repo      string `json:"repo,omitempty"`
	Published string `json:"published,omitempty"`
	Licence   string `json:"licence,omitempty"`
	Instances int    `json:"instances"`
	// Accounts names the plugin's instances for its page in Settings.
	Accounts []accountBrief `json:"accounts"`
	// Outdated counts the instances pinned to an older version than this one.
	Outdated int `json:"outdated"`
	// StorePackage says a downloaded package of this plugin is cached, so the
	// UI can offer a delete that purges it (see the pluginstore package).
	StorePackage bool          `json:"store_package,omitempty"`
	Settings     []settingView `json:"settings"`
	Presets      []presetView  `json:"presets"`
	// Permissions lists in plain words what the plugin may use.
	Permissions []pluginpkg.Row `json:"permissions"`
	// ReceiveOnly marks a channel plugin that can only receive messages.
	ReceiveOnly bool `json:"receive_only,omitempty"`
	// PairGroup links plugins that belong together, such as sending and receiving email.
	PairGroup string `json:"pair_group,omitempty"`
	// OAuth marks a plugin whose accounts connect through the core OAuth broker.
	OAuth bool `json:"oauth,omitempty"`
}

// accountBrief is one instance of a plugin: enough to list it, not to edit it.
type accountBrief struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Outdated bool   `json:"outdated"`
}

// presetView is a plugin's ready-made starting point for a new instance.
type presetView struct {
	ID       string            `json:"id"`
	Label    string            `json:"label"`
	Detail   string            `json:"detail,omitempty"`
	Name     string            `json:"name,omitempty"`
	Settings map[string]string `json:"settings"`
}

// presetViews converts a plugin's declared presets for the browser.
func presetViews(meta pluginmeta.Metadata) []presetView {
	out := make([]presetView, 0, len(meta.Presets))
	for _, p := range meta.Presets {
		out = append(out, presetView{ID: p.ID, Label: p.Label, Detail: p.Detail, Name: p.Name, Settings: p.Settings})
	}
	return out
}

// pluginViews lists installed plugins (optionally of one adapter) with their
// settings schema.
func (s *Server) pluginViews(ctx context.Context, adapter string) ([]pluginView, error) {
	list, err := s.d.Plugins.ListPlugins(ctx, adapter)
	if err != nil {
		return nil, err
	}
	out := make([]pluginView, 0, len(list))
	for _, p := range list {
		ins, err := s.d.Plugins.InstancesOf(ctx, p.ID)
		if err != nil {
			return nil, err
		}
		outdated := 0
		accounts := make([]accountBrief, 0, len(ins))
		for _, in := range ins {
			old := false
			if pending, err := s.d.Plugins.PendingUpgrade(ctx, in.ID); err == nil && pending != nil {
				outdated++
				old = true
			}
			accounts = append(accounts, accountBrief{ID: in.ID, Name: in.Name, Outdated: old})
		}
		on, err := s.d.Plugins.PluginEnabled(ctx, p.ID)
		if err != nil {
			return nil, err
		}
		perms := pluginpkg.Permissions(&p.Meta)
		if perms == nil {
			perms = []pluginpkg.Row{}
		}
		storePackage := false
		if s.d.Store != nil {
			if storePackage, err = s.d.Store.HasCachedPackages(ctx, p.ID); err != nil {
				return nil, err
			}
		}
		out = append(out, pluginView{ID: p.ID, Name: p.Meta.Name, Version: p.Version, Adapter: p.Adapter, Purpose: p.Meta.Purpose, Outdated: outdated,
			Installed: true, Enabled: on, Permissions: perms, Protected: s.d.Plugins.IsProtected(p.ID), Official: p.BuiltIn, Origin: p.Origin, StorePackage: storePackage,
			Author: p.Meta.Author, AuthorURL: p.Meta.AuthorURL, Repo: p.Meta.Repo, Published: p.Meta.Published, Licence: p.Meta.Licence, Instances: len(ins), Accounts: accounts, Settings: settingViews(p.Meta), Presets: presetViews(p.Meta),
			ReceiveOnly: p.Meta.Inbound != nil && p.Meta.Inbound.ReceiveOnly, PairGroup: p.Meta.PairGroup, OAuth: p.Meta.OAuth != nil})
	}
	return out, nil
}

// getPlugins lists installed plugins and the bundled ones that can be installed.
func (s *Server) getPlugins(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	out, err := s.pluginViews(ctx, "")
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not load plugins")
		return
	}
	if s.d.Bundled != nil {
		offers, err := s.d.Bundled.Offers(ctx)
		if err != nil {
			s.fail(w, http.StatusInternalServerError, "could not load plugins")
			return
		}
		for _, o := range offers {
			if !o.Installed {
				out = append(out, pluginView{ID: o.ID, Name: o.Name, Version: o.Version, Adapter: o.Adapter, Purpose: o.Purpose, Official: true, Origin: plugins.OriginBundled, Author: o.Author, AuthorURL: o.AuthorURL, Published: o.Published, Licence: o.Licence, Settings: []settingView{}, Presets: []presetView{}, Accounts: []accountBrief{}, Permissions: []pluginpkg.Row{}})
			}
		}
	}
	s.json(w, http.StatusOK, map[string]any{"plugins": out})
}

// installPlugin installs a bundled plugin that is not installed yet.
func (s *Server) installPlugin(w http.ResponseWriter, r *http.Request) {
	if s.d.Bundled == nil {
		s.fail(w, http.StatusNotFound, "not found")
		return
	}
	if err := s.d.Bundled.Install(r.Context(), r.PathValue("id")); err != nil {
		s.pluginErr(w, err)
		return
	}
	if s.d.Reload != nil {
		s.d.Reload(r.Context())
	}
	w.WriteHeader(http.StatusNoContent)
}

// setPluginEnabled switches a whole plugin on or off. The accounts keep their
// own switches, so switching back on restores them. The running tools are
// refreshed straight away, as when an account is switched.
func (s *Server) setPluginEnabled(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Enabled *bool `json:"enabled"`
	}
	if !s.readJSON(w, r, &in) {
		return
	}
	if in.Enabled == nil {
		s.fail(w, http.StatusBadRequest, "enabled must be true or false")
		return
	}
	id := r.PathValue("id")
	if err := s.d.Plugins.SetPluginEnabled(r.Context(), id, *in.Enabled); err != nil {
		s.pluginErr(w, err)
		return
	}
	if s.d.Reload != nil {
		s.d.Reload(r.Context())
	}
	w.WriteHeader(http.StatusNoContent)
}

// uninstallPlugin removes a plugin with all its instances, tool approvals,
// settings, secrets and skills.
func (s *Server) uninstallPlugin(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id := r.PathValue("id")
	if s.d.Plugins.IsProtected(id) {
		s.pluginErr(w, plugins.ErrProtected)
		return
	}
	ins, err := s.d.Plugins.InstancesOf(ctx, id)
	if err != nil {
		s.pluginErr(w, err)
		return
	}
	// Uninstall goes first: it refuses (and changes nothing) while a model role
	// still uses an instance, and approvals must survive such a refusal.
	if err := s.d.Plugins.Uninstall(ctx, id); err != nil {
		if !errors.Is(err, plugins.ErrNotFound) {
			s.pluginErr(w, err)
			return
		}
		s.fail(w, http.StatusNotFound, "not found")
		return
	}
	if s.d.Voice != nil {
		if err := s.d.Voice.Prefs.ClearPlugin(ctx, id); err != nil {
			s.fail(w, http.StatusInternalServerError, "the plugin was removed but the voice settings could not be cleared")
			return
		}
	}
	var revokeErr error
	for _, in := range ins {
		if _, err := s.d.Policy.RevokeServer(ctx, in.ID); err != nil {
			revokeErr = err
		}
	}
	if s.d.Reload != nil {
		s.d.Reload(ctx)
	}
	if revokeErr != nil {
		s.fail(w, http.StatusInternalServerError, "the plugin was removed but some tool approvals could not be cleared")
		return
	}
	// A purge also deletes the downloaded package cache, so reinstalling needs
	// the plugin store; a plain uninstall keeps it for offline reinstalls.
	if r.URL.Query().Get("purge") == "1" && s.d.Store != nil {
		if err := s.d.Store.DeleteCachedPackages(ctx, id); err != nil {
			s.fail(w, http.StatusInternalServerError, "the plugin was removed but the downloaded package could not be deleted")
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}
