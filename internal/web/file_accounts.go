// This file serves file-adapter account settings without invoking plugins.
package web

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"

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
	m.HandleFunc("POST /api/file-accounts/test-connection", s.testFileConnection)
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
		levels = append(levels, accessView{Name: level.Name, Label: level.Label, Description: level.Description})
	}
	s.json(w, http.StatusOK, map[string]any{
		"file-accounts": accounts, "plugins": kinds, "access_levels": levels, "default_access": pluginmeta.DefaultAccess(files.Adapter),
	})
}

// FileConnector tries file-account settings and connects saved accounts. Test must not save anything.
// Connect records the owner's connection (including a confirmed server fingerprint) for a saved account and
// refreshes the agent's tools. ForgetIdentity drops a saved fingerprint when the server address changes.
type FileConnector interface {
	Test(context.Context, files.ConnectionTest) error
	Connect(context.Context, string, string) error
	ForgetIdentity(context.Context, string) error
}

// fileAccountIn is the body of a file-account test, create or update request.
type fileAccountIn struct {
	calendarIn
	// ConfirmIdentity is the server fingerprint the owner confirmed after a 409 identity_required answer.
	ConfirmIdentity string `json:"confirm_identity"`
}

// fileConnectFailure maps a connection failure to a fixed, actionable owner message and logs nothing sensitive.
func (s *Server) fileConnectFailure(w http.ResponseWriter, err error) {
	var need *files.IdentityRequiredError
	var status *files.PeerStatusError
	var reason *files.SettingError
	switch {
	case errors.As(err, &need):
		host, port := need.HostPort()
		s.json(w, http.StatusConflict, map[string]any{
			"error": "confirm the server's fingerprint", "identity_required": true,
			"host": host, "port": port, "identity": need.Identity, "non_atomic_mutations": need.NonAtomicMutations,
		})
	case errors.As(err, &reason):
		s.fail(w, http.StatusBadRequest, reason.Msg)
	case errors.Is(err, files.ErrInvalidSettings):
		s.fail(w, http.StatusBadRequest, "Some settings are missing or not valid. Check the address, folder and login.")
	case errors.Is(err, files.ErrPeerNotFound):
		s.fail(w, http.StatusBadRequest, "The server answered, but the folder was not found. Check the address and folder path.")
	case errors.As(err, &status):
		switch status.Code {
		case http.StatusMethodNotAllowed, http.StatusNotImplemented:
			s.fail(w, http.StatusBadGateway, "The address answered but is not a WebDAV server. Check the full WebDAV address.")
		default:
			s.fail(w, http.StatusBadGateway, "The server answered with an unexpected error (HTTP "+strconv.Itoa(status.Code)+"). Check the address.")
		}
	case errors.Is(err, files.ErrPeerBadResponse):
		s.fail(w, http.StatusBadGateway, "The server's answer could not be used. It may redirect to another address or may not be the right kind of server. Check the address.")
	case errors.Is(err, context.DeadlineExceeded):
		s.fail(w, http.StatusGatewayTimeout, "The server did not answer in time. Try again later.")
	case errors.Is(err, files.ErrUnsupported), errors.Is(err, files.ErrBackendUnavailable), errors.Is(err, files.ErrTargetUnavailable):
		s.fail(w, http.StatusNotImplemented, "This kind of file account cannot be connected in this build.")
	default:
		if status, msg, peer := peerFailure(err); peer {
			s.fail(w, status, msg)
			return
		}
		s.fail(w, http.StatusBadGateway, "The connection could not be completed. Check the settings and try again.")
	}
}

// addHTTPS completes a typed server address that has no scheme by putting "https://" in front, so the
// owner can type just "webdav.example.com". Only url-type settings are touched, and an address that
// already names a scheme (even a refused one such as http://) is left for the normal checks to explain.
func addHTTPS(meta pluginmeta.Metadata, settings map[string]any) {
	for _, st := range meta.Settings {
		if st.Type != "url" {
			continue
		}
		v, ok := settings[st.Name].(string)
		if v = strings.TrimSpace(v); ok && v != "" && !strings.Contains(v, "://") {
			settings[st.Name] = "https://" + v
		} else if ok {
			settings[st.Name] = v
		}
	}
}

// fileConnector returns the connector or answers 501 when this build has none.
func (s *Server) fileConnector(w http.ResponseWriter) (FileConnector, bool) {
	if s.d.FileConnector == nil {
		s.fail(w, http.StatusNotImplemented, "file accounts are not available")
		return nil, false
	}
	return s.d.FileConnector, true
}

// testFileConnection tries typed settings without saving anything. An existing account id lets blank
// secrets fall back to the saved ones.
func (s *Server) testFileConnection(w http.ResponseWriter, r *http.Request) {
	var in fileAccountIn
	if !s.readJSON(w, r, &in) {
		return
	}
	conn, ok := s.fileConnector(w)
	if !ok {
		return
	}
	p, err := s.pluginFor(r.Context(), files.Adapter, in.PluginID)
	if err != nil {
		s.pluginErr(w, err)
		return
	}
	if in.ID != "" {
		if _, err := s.instanceOf(r.Context(), in.ID, files.Adapter); err != nil {
			s.fail(w, http.StatusNotFound, "not found")
			return
		}
	}
	addHTTPS(p.Meta, in.Settings)
	if err := conn.Test(r.Context(), files.ConnectionTest{Plugin: p, AccountID: in.ID, Settings: in.Settings, Identity: in.ConfirmIdentity}); err != nil {
		s.fileConnectFailure(w, err)
		return
	}
	s.json(w, http.StatusOK, map[string]bool{"connected": true})
}

// createFileAccount tests the typed settings, saves the account and connects it. Nothing is kept when the test fails.
func (s *Server) createFileAccount(w http.ResponseWriter, r *http.Request) {
	var in fileAccountIn
	if !s.readJSON(w, r, &in) {
		return
	}
	name, ok := cleanText(in.Name, 100)
	if !slug(in.ID) || !ok || name == "" {
		s.fail(w, http.StatusBadRequest, "an id (lowercase letters, digits, hyphens) and a name are required")
		return
	}
	conn, ok := s.fileConnector(w)
	if !ok {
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
	// The owner typed the address, so a private-network address is allowed; plain HTTP never is.
	private := true
	addHTTPS(p.Meta, in.Settings)
	if msg, ok := checkDestinations(p.Meta, in.Settings, false, private); !ok {
		s.fail(w, http.StatusBadRequest, msg)
		return
	}
	if err := conn.Test(r.Context(), files.ConnectionTest{Plugin: p, Settings: in.Settings, Identity: in.ConfirmIdentity}); err != nil {
		s.fileConnectFailure(w, err)
		return
	}
	inst, err := s.d.Plugins.CreateInstance(r.Context(), plugins.CreateInstanceInput{
		ID: in.ID, PluginID: p.ID, PluginVersion: p.Version, Name: name, Enabled: true, Deletable: true,
		Settings: in.Settings, Access: in.Access, ApprovePermissions: true, ApprovePrivateNet: private,
	})
	if err != nil {
		s.pluginErr(w, err)
		return
	}
	if err := conn.Connect(r.Context(), inst.ID, in.ConfirmIdentity); err != nil {
		// A half-made account would look usable but never work, so remove it.
		_, _ = s.d.Policy.RevokeServer(r.Context(), inst.ID)
		_ = s.d.Plugins.DeleteInstance(r.Context(), inst.ID)
		s.fileConnectFailure(w, err)
		return
	}
	s.recordFileCheck(r, inst.ID)
	got, err := s.d.Plugins.GetInstance(r.Context(), inst.ID)
	if err != nil {
		s.pluginErr(w, err)
		return
	}
	s.json(w, http.StatusCreated, s.fileAccountView(r, got))
}

// recordFileCheck stores a first health result so the new card shows "Connected". A failure is not fatal here.
func (s *Server) recordFileCheck(r *http.Request, id string) {
	if s.d.FileAccountStatus != nil {
		_ = s.d.FileAccountStatus.Check(r.Context(), id)
	}
}

// updateFileAccount switches an account on or off, renames it, changes its access, or reconfigures it.
// Changed connection settings are tested first and the account is reconnected; a failed test changes nothing.
func (s *Server) updateFileAccount(w http.ResponseWriter, r *http.Request) {
	var in fileAccountIn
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
	reconfigure := len(in.Settings) > 0 || len(in.ClearSecrets) > 0
	if reconfigure {
		conn, ok := s.fileConnector(w)
		if !ok {
			return
		}
		secrets := map[string]bool{}
		declared := map[string]bool{}
		for _, st := range p.Meta.Settings {
			declared[st.Name] = true
			if st.Type == "secret" {
				secrets[st.Name] = true
			}
		}
		addHTTPS(p.Meta, in.Settings)
		settings := map[string]any{}
		for k, v := range cur.Settings {
			// Stored values the schema does not declare (such as a saved SFTP fingerprint) are not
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
		private := true
		if msg, ok := checkDestinations(p.Meta, settings, false, private); !ok {
			s.fail(w, http.StatusBadRequest, msg)
			return
		}
		if len(in.ClearSecrets) == 0 {
			if err := conn.Test(r.Context(), files.ConnectionTest{Plugin: p, AccountID: cur.ID, Settings: settings, Identity: in.ConfirmIdentity}); err != nil {
				s.fileConnectFailure(w, err)
				return
			}
		}
		if _, err := s.d.Plugins.UpdateSettings(r.Context(), cur.ID, settings, in.ClearSecrets, nil, &private); err != nil {
			s.pluginErr(w, err)
			return
		}
		if cur.Enabled {
			if err := conn.Connect(r.Context(), cur.ID, in.ConfirmIdentity); err != nil {
				s.fileConnectFailure(w, err)
				return
			}
			s.recordFileCheck(r, cur.ID)
		}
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
	if in.Enabled != nil && *in.Enabled != cur.Enabled {
		if err := s.d.Plugins.SetEnabled(r.Context(), cur.ID, *in.Enabled); err != nil {
			s.pluginErr(w, err)
			return
		}
		if *in.Enabled && !reconfigure {
			// Switching on re-connects with the saved settings and fingerprint.
			if conn, ok := s.fileConnector(w); ok {
				if err := conn.Connect(r.Context(), cur.ID, ""); err != nil {
					_ = s.d.Plugins.SetEnabled(r.Context(), cur.ID, false)
					s.fileConnectFailure(w, err)
					return
				}
				s.recordFileCheck(r, cur.ID)
			} else {
				return
			}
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
