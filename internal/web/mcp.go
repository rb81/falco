// This file serves the MCP consent API. External tools are denied by default:
// a tool can be used by workers only after the user approves that exact
// version here. The built-in Exa server can be switched on or off and given an
// API key (write-only), but its address cannot be edited and it cannot be
// deleted.
package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"falco/internal/mcpclient"
	"falco/internal/plugins"
	"falco/internal/toolpolicy"
)

// mcpPluginID and mcpPluginVersion identify the bundled MCP plugin.
const (
	mcpPluginID      = "mcp"
	mcpPluginVersion = "1.0.0"
)

// mcpRoutes registers the MCP endpoints.
func (s *Server) mcpRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/mcp", s.getMCP)
	m.HandleFunc("POST /api/mcp/servers", s.createMCP)
	m.HandleFunc("PUT /api/mcp/servers/{id}", s.updateMCP)
	m.HandleFunc("DELETE /api/mcp/servers/{id}", s.deleteMCP)
	m.HandleFunc("POST /api/mcp/servers/{id}/discover", s.discoverMCP)
	m.HandleFunc("PUT /api/mcp/servers/{id}/tools/{name}", s.putMCPTool)
}

// toolView is one discovered tool. Description is untrusted server text and
// must be shown only as plain text.
type toolView struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Version     string `json:"version"`
	Approved    bool   `json:"approved"`
	Recommended bool   `json:"recommended"`
	Billable    bool   `json:"billable"`
}

// mcpHealth is the outcome of the latest reachability check. State is "ok",
// "error" or "unchecked"; a switched-off server is reported as "off" without
// being checked. Detail is a short redacted reason shown next to the status.
type mcpHealth struct {
	State     string `json:"state"`
	Detail    string `json:"detail,omitempty"`
	CheckedAt string `json:"checked_at,omitempty"`
}

// serverView is one MCP server with its tools and health.
type serverView struct {
	instanceView
	Builtin bool       `json:"builtin"`
	Health  mcpHealth  `json:"health"`
	Tools   []toolView `json:"tools"`
}

// setHealth records a check result for an instance. It is stored in the
// database so it survives a restart; a failure to store it only means the
// result is forgotten sooner.
func (s *Server) setHealth(id, state, detail string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = s.d.Plugins.SetHealth(ctx, id, state, detail)
}

// healthOf returns what is known about an instance's health: the stored result
// of its latest check, "unchecked" if it never had one, or "off" if disabled.
func (s *Server) healthOf(in plugins.Instance) mcpHealth {
	if !in.Enabled {
		return mcpHealth{State: "off"}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	h, ok, err := s.d.Plugins.GetHealth(ctx, in.ID)
	if err != nil || !ok {
		return mcpHealth{State: "unchecked"}
	}
	return mcpHealth{State: h.State, Detail: h.Detail, CheckedAt: h.CheckedAt}
}

// viewTools converts stored tools for the browser, redacting their text.
func (s *Server) viewTools(serverID string, list []toolpolicy.StoredTool) []toolView {
	out := make([]toolView, 0, len(list))
	for _, st := range list {
		var def struct {
			Description string `json:"description"`
		}
		_ = json.Unmarshal(st.Tool.Definition, &def)
		tv := toolView{Name: st.Tool.Name, Description: s.redact(def.Description), Version: st.Tool.Version, Approved: st.Approved}
		if serverID == mcpclient.ExaInstanceID {
			for _, r := range mcpclient.RecommendedExaTools {
				if r == st.Tool.Name {
					tv.Recommended = true
				}
			}
			tv.Billable = !tv.Recommended
		}
		out = append(out, tv)
	}
	return out
}

// loadServer builds the view of one MCP instance.
func (s *Server) loadServer(r *http.Request, in plugins.Instance) (serverView, error) {
	list, err := s.d.Policy.List(r.Context(), in.ID)
	if err != nil {
		return serverView{}, err
	}
	return serverView{instanceView: viewInstance(in), Builtin: in.ID == mcpclient.ExaInstanceID, Health: s.healthOf(in), Tools: s.viewTools(in.ID, list)}, nil
}

// getMCP lists MCP servers and their tools.
func (s *Server) getMCP(w http.ResponseWriter, r *http.Request) {
	all, err := s.d.Plugins.ListInstances(r.Context())
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not load servers")
		return
	}
	out := []serverView{}
	for _, in := range all {
		if in.PluginID != mcpPluginID {
			continue
		}
		v, err := s.loadServer(r, in)
		if err != nil {
			s.fail(w, http.StatusInternalServerError, "could not load tools")
			return
		}
		out = append(out, v)
	}
	if s.d.Reload != nil {
		s.d.Reload(r.Context())
	}
	s.json(w, http.StatusOK, map[string]any{"servers": out})
}

// mcpIn is the body of MCP server create and update requests.
type mcpIn struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	ServerURL     string `json:"server_url"`
	APIKey        string `json:"api_key"`
	ClearAPIKey   bool   `json:"clear_api_key"`
	Approve       bool   `json:"approve"`
	AllowInsecure *bool  `json:"allow_insecure_http"`
	AllowPrivate  *bool  `json:"allow_private_network"`
	Enabled       *bool  `json:"enabled"`
}

// createMCP adds a user-defined MCP server. It has no tools until discovery
// and approval.
func (s *Server) createMCP(w http.ResponseWriter, r *http.Request) {
	var in mcpIn
	if !s.readJSON(w, r, &in) {
		return
	}
	name, ok := cleanText(in.Name, 100)
	if !slug(in.ID) || in.ID == mcpclient.ExaInstanceID || !ok || !in.Approve {
		s.fail(w, http.StatusBadRequest, "an id (lowercase letters, digits, hyphens), a name and your approval of the destination are required")
		return
	}
	insecure, private := in.AllowInsecure != nil && *in.AllowInsecure, in.AllowPrivate != nil && *in.AllowPrivate
	if msg, ok := checkApprovals(in.ServerURL, insecure, private); !ok {
		s.fail(w, http.StatusBadRequest, msg)
		return
	}
	settings := map[string]any{"server_url": in.ServerURL}
	if in.APIKey != "" {
		settings["api_key"] = in.APIKey
	}
	inst, err := s.d.Plugins.CreateInstance(r.Context(), plugins.CreateInstanceInput{
		ID: in.ID, PluginID: mcpPluginID, PluginVersion: mcpPluginVersion, Name: name, Enabled: true, Deletable: true,
		Settings: settings, ApprovePermissions: true, ApproveHTTPInsecure: insecure, ApprovePrivateNet: private,
	})
	if err != nil {
		s.pluginErr(w, err)
		return
	}
	v, _ := s.loadServer(r, inst)
	s.json(w, http.StatusCreated, v)
}

// mcpInstance loads an MCP instance by path id or writes a 404.
func (s *Server) mcpInstance(w http.ResponseWriter, r *http.Request) (plugins.Instance, bool) {
	inst, err := s.d.Plugins.GetInstance(r.Context(), r.PathValue("id"))
	if err != nil || inst.PluginID != mcpPluginID {
		s.fail(w, http.StatusNotFound, "not found")
		return plugins.Instance{}, false
	}
	return inst, true
}

// updateMCP changes a server's toggle, key or (for user servers only) address.
// An address change revokes every approval for the server, because the tools
// behind a new address are different tools.
func (s *Server) updateMCP(w http.ResponseWriter, r *http.Request) {
	var in mcpIn
	if !s.readJSON(w, r, &in) {
		return
	}
	cur, ok := s.mcpInstance(w, r)
	if !ok {
		return
	}
	builtin := cur.ID == mcpclient.ExaInstanceID
	if builtin && (in.ServerURL != "" || in.AllowInsecure != nil || in.AllowPrivate != nil) {
		s.fail(w, http.StatusForbidden, "the address of the built-in server cannot be changed")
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
	oldURL, _ := settings["server_url"].(string)
	if in.ServerURL != "" {
		settings["server_url"] = in.ServerURL
	}
	newURL, _ := settings["server_url"].(string)
	if !builtin {
		if msg, ok := checkApprovals(newURL, insecure, private); !ok {
			s.fail(w, http.StatusBadRequest, msg)
			return
		}
	}
	if in.APIKey != "" {
		settings["api_key"] = in.APIKey
	}
	var clear []string
	if in.ClearAPIKey {
		clear = []string{"api_key"}
	}
	if _, err := s.d.Plugins.UpdateSettings(r.Context(), cur.ID, settings, clear, &insecure, &private); err != nil {
		s.pluginErr(w, err)
		return
	}
	if newURL != oldURL {
		if _, err := s.d.Policy.RevokeServer(r.Context(), cur.ID); err != nil {
			s.fail(w, http.StatusInternalServerError, "address saved but approvals could not be revoked")
			return
		}
	}
	if in.Enabled != nil {
		if err := s.d.Plugins.SetEnabled(r.Context(), cur.ID, *in.Enabled); err != nil {
			s.pluginErr(w, err)
			return
		}
	}
	got, err := s.d.Plugins.GetInstance(r.Context(), cur.ID)
	if err != nil {
		s.pluginErr(w, err)
		return
	}
	v, err := s.loadServer(r, got)
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not load tools")
		return
	}
	s.json(w, http.StatusOK, v)
}

// deleteMCP removes a user server and its approvals. The built-in server
// cannot be removed.
func (s *Server) deleteMCP(w http.ResponseWriter, r *http.Request) {
	cur, ok := s.mcpInstance(w, r)
	if !ok {
		return
	}
	if cur.ID == mcpclient.ExaInstanceID || !cur.Deletable {
		s.fail(w, http.StatusForbidden, "the built-in server cannot be deleted; switch it off instead")
		return
	}
	if _, err := s.d.Policy.RevokeServer(r.Context(), cur.ID); err != nil {
		s.fail(w, http.StatusInternalServerError, "could not revoke approvals")
		return
	}
	if err := s.d.Plugins.DeleteInstance(r.Context(), cur.ID); err != nil {
		s.pluginErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// discoverMCP asks the server for its tools. New or changed tools arrive denied.
// It doubles as the health check: success means the server is reachable and
// answering, and the result is remembered for the status light.
func (s *Server) discoverMCP(w http.ResponseWriter, r *http.Request) {
	cur, ok := s.mcpInstance(w, r)
	if !ok {
		return
	}
	if !cur.Enabled {
		s.fail(w, http.StatusConflict, "the server is switched off")
		return
	}
	res, err := s.d.MCP.Discover(r.Context(), cur.ID)
	if err != nil {
		status := http.StatusBadGateway
		msg := "the server could not be reached or returned an invalid list"
		if errors.Is(err, mcpclient.ErrAuth) {
			msg = "the server rejected the credentials"
		} else if errors.Is(err, mcpclient.ErrRateLimited) {
			msg = "the server is rate limiting requests; try again later"
		}
		s.setHealth(cur.ID, "error", msg)
		s.fail(w, status, msg)
		return
	}
	s.setHealth(cur.ID, "ok", "")
	rejected := []map[string]string{}
	for _, rj := range res.Rejected {
		rejected = append(rejected, map[string]string{"name": s.redact(rj.Name), "reason": s.redact(rj.Reason)})
	}
	s.json(w, http.StatusOK, map[string]any{"tools": s.viewTools(cur.ID, res.Tools), "rejected": rejected})
}

// putMCPTool approves or revokes one tool. The request must name the exact
// version the user reviewed; if the tool changed since, nothing is approved.
func (s *Server) putMCPTool(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Approved bool   `json:"approved"`
		Version  string `json:"version"`
	}
	if !s.readJSON(w, r, &in) {
		return
	}
	cur, ok := s.mcpInstance(w, r)
	if !ok {
		return
	}
	list, err := s.d.Policy.List(r.Context(), cur.ID)
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not load tools")
		return
	}
	name := r.PathValue("name")
	for _, st := range list {
		if st.Tool.Name != name {
			continue
		}
		if st.Tool.Version != in.Version {
			s.fail(w, http.StatusConflict, "the tool changed; review it again")
			return
		}
		if in.Approved {
			err = s.d.Policy.Approve(r.Context(), st.Tool)
		} else {
			_, err = s.d.Policy.Revoke(r.Context(), st.Tool)
		}
		if err != nil {
			s.fail(w, http.StatusInternalServerError, "could not save the decision")
			return
		}
		s.json(w, http.StatusOK, map[string]any{"name": name, "approved": in.Approved})
		return
	}
	s.fail(w, http.StatusNotFound, "not found")
}
