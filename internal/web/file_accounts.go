// This file serves file-adapter account settings without invoking plugins.
package web

import (
	"context"
	"errors"
	"net/http"

	"falco/internal/files"
	"falco/internal/pluginmeta"
	"falco/internal/plugins"
)

// FileAccountStatus reports currently authorized worker tools and runs a bounded,
// non-mutating check. Implementations must recheck account and endpoint authority,
// record only safe health results under the authorization lease, and avoid
// exposing file contents.
type FileAccountStatus interface {
	Check(context.Context, string) error
	Tools(context.Context, string) ([]string, error)
}

// fileAccountRoutes registers the account settings and check endpoints.
func (s *Server) fileAccountRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/file-accounts", s.getFileAccounts)
	m.HandleFunc("POST /api/file-accounts", s.createFileAccount)
	m.HandleFunc("PUT /api/file-accounts/{id}", s.updateFileAccount)
	m.HandleFunc("DELETE /api/file-accounts/{id}", s.deleteFileAccount)
	m.HandleFunc("POST /api/file-accounts/{id}/test", s.testFileAccount)
}

// fileAccountView exposes settings, historical check health and current tool status.
func (s *Server) fileAccountView(r *http.Request, in plugins.Instance) calendarView {
	var tools []string
	if !in.Enabled || in.ApprovedDigest != in.PluginDigest {
		tools = []string{}
	} else if s.d.FileAccountStatus != nil {
		if names, err := s.d.FileAccountStatus.Tools(r.Context(), in.ID); err == nil {
			tools = append([]string{}, names...)
		}
	}
	uploadAvailable := false
	if capabilities, ok := s.d.OwnerFiles.(OwnerFileCapabilities); ok {
		uploadAvailable = capabilities.OwnerUploadAvailable(r.Context(), in.ID)
	}
	health := s.healthOf(in)
	if in.Enabled && s.d.FileAccountStatus == nil {
		health = mcpHealth{State: "unchecked"}
	}
	return calendarView{
		instanceView: s.viewOf(r.Context(), in), Access: in.Access, Health: health,
		Tools: tools, OwnerUploadAvailable: &uploadAvailable,
	}
}

// fileAccountInstance limits account operations to the files adapter.
func (s *Server) fileAccountInstance(w http.ResponseWriter, r *http.Request) (plugins.Instance, bool) {
	in, err := s.instanceOf(r.Context(), r.PathValue("id"), files.Adapter)
	if err != nil {
		s.fail(w, http.StatusNotFound, "not found")
		return plugins.Instance{}, false
	}
	return in, true
}

// getFileAccounts lists accounts, plugin schemas and access levels.
func (s *Server) getFileAccounts(w http.ResponseWriter, r *http.Request) {
	all, err := s.instancesOfAdapter(r.Context(), files.Adapter)
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not load file accounts")
		return
	}
	kinds, err := s.pluginViews(r.Context(), files.Adapter)
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not load file accounts")
		return
	}
	accounts := make([]calendarView, 0, len(all))
	for _, in := range all {
		accounts = append(accounts, s.fileAccountView(r, in))
	}
	levels := []accessView{}
	for _, level := range pluginmeta.AccessLevels(files.Adapter) {
		levels = append(levels, accessView{Name: level.Name, Label: level.Label, Description: level.Description + " The same level also limits your actions in Files."})
	}
	s.json(w, http.StatusOK, map[string]any{
		"file-accounts": accounts, "plugins": kinds, "access_levels": levels, "default_access": pluginmeta.DefaultAccess(files.Adapter),
	})
}

// createFileAccount saves approved settings without claiming to connect.
func (s *Server) createFileAccount(w http.ResponseWriter, r *http.Request) {
	var in calendarIn
	if !s.readJSON(w, r, &in) {
		return
	}
	name, ok := cleanText(in.Name, 100)
	if !slug(in.ID) || !ok || !in.Approve {
		s.fail(w, http.StatusBadRequest, "an id (lowercase letters, digits, hyphens), a name and your approval of the destination are required")
		return
	}
	if _, err := s.d.Plugins.GetInstance(r.Context(), in.ID); err == nil {
		s.fail(w, http.StatusConflict, "an account or plugin instance with this id already exists")
		return
	} else if !errors.Is(err, plugins.ErrNotFound) {
		s.pluginErr(w, err)
		return
	}
	if in.Access != "" && !pluginmeta.ValidAccess(files.Adapter, in.Access) {
		s.fail(w, http.StatusBadRequest, "unknown access level")
		return
	}
	p, err := s.pluginFor(r.Context(), files.Adapter, in.PluginID)
	if err != nil {
		s.pluginErr(w, err)
		return
	}
	insecure, private := in.AllowInsecure != nil && *in.AllowInsecure, in.AllowPrivate != nil && *in.AllowPrivate
	if msg, ok := checkDestinations(p.Meta, in.Settings, insecure, private); !ok {
		s.fail(w, http.StatusBadRequest, msg)
		return
	}
	inst, err := s.d.Plugins.CreateInstance(r.Context(), plugins.CreateInstanceInput{
		ID: in.ID, PluginID: p.ID, PluginVersion: p.Version, Name: name, Enabled: true, Deletable: true,
		Settings: in.Settings, Access: in.Access, ApprovePermissions: true,
		ApproveHTTPInsecure: insecure, ApprovePrivateNet: private,
	})
	if err != nil {
		s.pluginErr(w, err)
		return
	}
	s.json(w, http.StatusCreated, s.fileAccountView(r, inst))
}

// updateFileAccount changes settings and access without invoking any plugin.
func (s *Server) updateFileAccount(w http.ResponseWriter, r *http.Request) {
	var in calendarIn
	if !s.readJSON(w, r, &in) {
		return
	}
	cur, ok := s.fileAccountInstance(w, r)
	if !ok {
		return
	}
	if in.Access != "" && !pluginmeta.ValidAccess(files.Adapter, in.Access) {
		s.fail(w, http.StatusBadRequest, "unknown access level")
		return
	}
	name, valid := cleanText(in.Name, 100)
	if in.Name != "" && !valid {
		s.fail(w, http.StatusBadRequest, "the name is not valid text (100 bytes at most)")
		return
	}
	p, err := s.d.Plugins.GetPlugin(r.Context(), cur.PluginID, cur.PluginVersion)
	if err != nil {
		s.pluginErr(w, err)
		return
	}
	insecure, private := cur.ApprovedHTTPInsecure, cur.ApprovedPrivateNet
	if in.AllowInsecure != nil {
		insecure = *in.AllowInsecure
	}
	if in.AllowPrivate != nil {
		private = *in.AllowPrivate
	}
	secrets := map[string]bool{}
	declared := map[string]bool{}
	for _, st := range p.Meta.Settings {
		declared[st.Name] = true
		if st.Type == "secret" {
			secrets[st.Name] = true
		}
	}
	settings := map[string]any{}
	for k, v := range cur.Settings {
		// Stored values the schema does not declare (such as an approved SFTP host-key pin) are not
		// input. The store keeps them, so they are not sent back to validation.
		if declared[k] {
			settings[k] = v
		}
	}
	for k, v := range in.Settings {
		if text, ok := v.(string); ok && text == "" {
			if !secrets[k] {
				delete(settings, k)
			}
			continue
		}
		settings[k] = v
	}
	if msg, ok := checkDestinations(p.Meta, settings, insecure, private); !ok {
		s.fail(w, http.StatusBadRequest, msg)
		return
	}
	if _, err := s.d.Plugins.UpdateSettings(r.Context(), cur.ID, settings, in.ClearSecrets, &insecure, &private); err != nil {
		s.pluginErr(w, err)
		return
	}
	if in.Name != "" && name != cur.Name {
		if err := s.d.Plugins.SetName(r.Context(), cur.ID, name); err != nil {
			s.pluginErr(w, err)
			return
		}
	}
	if in.Access != "" && in.Access != cur.Access {
		if err := s.d.Plugins.SetAccess(r.Context(), cur.ID, in.Access); err != nil {
			s.pluginErr(w, err)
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
	s.json(w, http.StatusOK, s.fileAccountView(r, got))
}

// deleteFileAccount removes the account and any recorded tool approvals.
func (s *Server) deleteFileAccount(w http.ResponseWriter, r *http.Request) {
	cur, ok := s.fileAccountInstance(w, r)
	if !ok {
		return
	}
	if _, err := s.d.Policy.RevokeServer(r.Context(), cur.ID); err != nil {
		s.fail(w, http.StatusInternalServerError, "could not revoke tools")
		return
	}
	if err := s.d.Plugins.DeleteInstance(r.Context(), cur.ID); err != nil {
		s.pluginErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// testFileAccount requests a bounded read-only check and maps safe errors.
func (s *Server) testFileAccount(w http.ResponseWriter, r *http.Request) {
	cur, ok := s.fileAccountInstance(w, r)
	if !ok {
		return
	}
	if !cur.Enabled {
		s.fail(w, http.StatusConflict, "the file account is switched off")
		return
	}
	if cur.ApprovedDigest != cur.PluginDigest {
		s.fail(w, http.StatusConflict, "the file account needs approval")
		return
	}
	if s.d.FileAccountStatus == nil {
		s.fail(w, http.StatusNotImplemented, "file account connection checks are not available")
		return
	}
	if err := s.d.FileAccountStatus.Check(r.Context(), cur.ID); err != nil {
		status, msg, peer := peerFailure(err)
		switch {
		case peer:
			s.fail(w, status, msg)
		case errors.Is(err, files.ErrCheckSuperseded):
			s.fail(w, http.StatusConflict, "the check was superseded; try again")
		case errors.Is(err, files.ErrTargetUnapproved), errors.Is(err, files.ErrDisabled), errors.Is(err, files.ErrToolDenied), errors.Is(err, files.ErrToolChanged), errors.Is(err, plugins.ErrUnapproved):
			// review_required tells the browser to open the endpoint review, which shows any identity to confirm.
			s.json(w, http.StatusConflict, map[string]any{"error": "the file account needs approval", "review_required": true})
		case errors.Is(err, files.ErrTargetUnavailable), errors.Is(err, files.ErrBackendUnavailable), errors.Is(err, files.ErrUnsupported):
			s.fail(w, http.StatusNotImplemented, "file account connection checks are not available")
		default:
			const msg = "the file account check failed"
			s.fail(w, http.StatusBadGateway, msg)
		}
		return
	}
	s.json(w, http.StatusOK, map[string]bool{"checked": true})
}
