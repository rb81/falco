// This file serves the restart endpoint: the UI asks the process to stop and
// start itself again, so a staged restore (or a newer binary) takes effect
// without the owner touching a terminal. The re-exec itself lives in
// cmd/falco; this file only maps HTTP to the injected callback.
package web

import "net/http"

// restartRoutes registers the restart endpoint.
func (s *Server) restartRoutes(m *http.ServeMux) {
	m.HandleFunc("POST /api/restart", s.restart)
}

// restart answers POST /api/restart. The reply is written first; the injected
// callback then begins the graceful shutdown, and in-flight requests — this
// one included — get the usual grace period, so the owner's browser sees the
// answer before the server goes away. Without the callback wired the endpoint
// answers 501, like the other optional dependencies.
func (s *Server) restart(w http.ResponseWriter, r *http.Request) {
	if s.d.Restart == nil {
		s.fail(w, http.StatusNotImplemented, "restart is not available")
		return
	}
	s.json(w, http.StatusOK, map[string]any{"restarting": true})
	s.d.Restart()
}
