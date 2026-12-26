// This file serves the version endpoint: the running binary's release version,
// stamped at build time in cmd/falco, so the Settings page can show it and a
// later update check can compare it against the newest release.
package web

import "net/http"

// versionRoutes registers the version endpoint.
func (s *Server) versionRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/version", s.version)
}

// version answers GET /api/version with the build-stamped release version. An
// unconfigured version means a development build, which reports "dev" like
// cmd/falco's unstamped variable does. It reads only the server's own
// configuration, so it cannot fail.
func (s *Server) version(w http.ResponseWriter, r *http.Request) {
	v := s.cfg.Version
	if v == "" {
		v = "dev"
	}
	s.json(w, http.StatusOK, map[string]any{"version": v})
}
