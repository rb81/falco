// This file serves the endpoints for adding a plugin from a zip file. Adding
// takes two steps so the user decides with the facts in front of them: the
// upload is read and reviewed but not installed, then the user confirms or
// rejects it. A package that is rejected, blocked or left alone is discarded
// from memory and nothing is stored. Like the rest of the web layer, this code
// never names a plugin; it works from the package's own metadata.
package web

import (
	"context"
	"errors"
	"io"
	"mime"
	"net/http"
	"strings"
	"time"

	"falco/internal/attachments"
	"falco/internal/backup"
	"falco/internal/library"
	"falco/internal/pluginpkg"
	"falco/internal/plugins"
)

const (
	// uploadTTL is how long a reviewed upload waits for the user's decision.
	uploadTTL = 15 * time.Minute
	// uploadMax is how many reviewed uploads may wait at once.
	uploadMax = 4
)

// uploadRoutes registers the add-a-plugin endpoints.
func (s *Server) uploadRoutes(m *http.ServeMux) {
	m.HandleFunc("POST /api/plugins/upload", s.uploadPlugin)
	m.HandleFunc("POST /api/plugins/upload/{token}/confirm", s.confirmUpload)
	m.HandleFunc("DELETE /api/plugins/upload/{token}", s.rejectUpload)
}

// uploadBodyLimit is the body limit for endpoints that need more room than
// the configured default: the plugin upload, conversation attachments, the
// library and the timer replacement review. Every other endpoint uses the
// configured, much smaller limit. The timer replacement limits match the ones
// replacementInput re-applies in the handler.
func uploadBodyLimit(path string) int64 {
	if path == "/api/plugins/upload" {
		return pluginpkg.MaxZipBytes
	}
	if strings.HasPrefix(path, "/api/conversations/") && strings.HasSuffix(path, "/attachments") {
		return attachments.MaxBytes + 1
	}
	if path == "/api/library" {
		return library.MaxFileBytes + 1
	}
	if path == "/api/backups/restore" {
		return backup.MaxArchiveBytes + 1
	}
	if strings.HasPrefix(path, "/api/timers/") {
		if strings.HasSuffix(path, "/replacement-preview") {
			return replacementPreviewMaxBytes
		}
		if strings.HasSuffix(path, "/replace") {
			return replacementMaxBytes
		}
	}
	return 0
}

// reviewEnv connects the review to the running system: the load checks for
// the plugin's source and its voice modules, and the lookup of what is
// installed under an id.
func (s *Server) reviewEnv() pluginpkg.Env {
	env := pluginpkg.Env{
		Lookup: func(ctx context.Context, id string) (pluginpkg.Existing, error) {
			p, err := s.d.Plugins.Latest(ctx, id)
			if errors.Is(err, plugins.ErrNotFound) {
				return pluginpkg.Existing{}, nil
			}
			if err != nil {
				return pluginpkg.Existing{}, err
			}
			return pluginpkg.Existing{Found: true, Version: p.Version, Official: p.BuiltIn, Digest: p.Digest, Records: p.Meta.Records}, nil
		},
	}
	if s.d.PluginCheck != nil {
		env.Load = s.d.PluginCheck
	}
	if s.d.PluginModuleCheck != nil {
		env.LoadModule = s.d.PluginModuleCheck
	}
	return env
}

// uploadPlugin reads a zip and answers with its review. A package with no
// blocking finding is kept in memory under a token; a blocked one is not kept.
func (s *Server) uploadPlugin(w http.ResponseWriter, r *http.Request) {
	if mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || (mt != "application/zip" && mt != "application/octet-stream") {
		s.fail(w, http.StatusUnsupportedMediaType, "send the zip file as application/zip")
		return
	}
	data, err := io.ReadAll(r.Body)
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			s.fail(w, http.StatusRequestEntityTooLarge, "the file is too large")
		} else {
			s.fail(w, http.StatusBadRequest, "the upload could not be read")
		}
		return
	}
	pkg, err := pluginpkg.Open(data)
	if err != nil {
		s.fail(w, http.StatusBadRequest, strings.TrimPrefix(err.Error(), "plugin package: "))
		return
	}
	review, err := pluginpkg.Inspect(r.Context(), pkg, s.reviewEnv())
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not review the plugin")
		return
	}
	out := map[string]any{"review": review, "token": "", "expires_at": ""}
	if !review.Blocked {
		token, exp, err := s.staging.Put(pkg, review)
		if errors.Is(err, pluginpkg.ErrTooMany) {
			s.fail(w, http.StatusTooManyRequests, strings.TrimPrefix(err.Error(), "plugin package: "))
			return
		}
		if err != nil {
			s.fail(w, http.StatusInternalServerError, "could not hold the plugin for review")
			return
		}
		out["token"], out["expires_at"] = token, exp.UTC().Format(time.RFC3339)
	}
	s.json(w, http.StatusOK, out)
}

// confirmUpload installs a reviewed package after the user approved it. The
// review is run again first, because what is installed may have changed while
// the user was reading.
func (s *Server) confirmUpload(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	st, ok := s.staging.Take(r.PathValue("token"))
	if !ok {
		s.fail(w, http.StatusNotFound, "this upload has expired; add the plugin again")
		return
	}
	review, err := pluginpkg.Inspect(ctx, st.Package, s.reviewEnv())
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "could not review the plugin")
		return
	}
	if review.Blocked {
		s.fail(w, http.StatusConflict, "conflict: the plugin can no longer be installed; add it again to see why")
		return
	}
	in := plugins.ThirdPartyInput{Source: st.Package.Source}
	in.Files = map[string][]byte{}
	if st.Package.Module != nil {
		in.Files[pluginpkg.ModuleFile] = st.Package.Module
	}
	for name, b := range st.Package.Cards {
		in.Files[name] = b
	}
	p, err := s.d.Plugins.InstallThirdParty(ctx, in)
	if err != nil {
		s.pluginErr(w, err)
		return
	}
	if review.Replaces != "" {
		if err := s.d.Plugins.UpgradeInstances(ctx, p.ID, p.Version); err != nil {
			s.fail(w, http.StatusInternalServerError, "the plugin was installed but its accounts could not be moved to the new version")
			return
		}
	}
	if s.d.Reload != nil {
		s.d.Reload(ctx)
	}
	s.json(w, http.StatusOK, map[string]any{"id": p.ID, "version": p.Version})
}

// rejectUpload discards a reviewed package. Nothing was stored, so there is
// nothing else to undo.
func (s *Server) rejectUpload(w http.ResponseWriter, r *http.Request) {
	s.staging.Drop(r.PathValue("token"))
	w.WriteHeader(http.StatusNoContent)
}
