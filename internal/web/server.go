// Package web is Falco's web server and browser interface (the files in
// static/). server.go builds the server: configuration, dependencies, routing
// and the security layers every request passes through (authority check, secure
// headers, session, CSRF and size limits).
package web

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"

	"falco/internal/appconfig"
	"falco/internal/artifacts"
	"falco/internal/attachments"
	"falco/internal/auth"
	"falco/internal/autopilot"
	"falco/internal/backup"
	"falco/internal/bundled"
	"falco/internal/calendar"
	"falco/internal/cards"
	"falco/internal/channel"
	"falco/internal/deletion"
	embedsvc "falco/internal/embed"
	"falco/internal/inference"
	"falco/internal/instructions"
	"falco/internal/library"
	"falco/internal/mcpclient"
	"falco/internal/memory"
	"falco/internal/orchestrator"
	"falco/internal/pluginpkg"
	"falco/internal/plugins"
	"falco/internal/pluginstore"
	"falco/internal/reading"
	"falco/internal/records"
	"falco/internal/redact"
	"falco/internal/refs"
	"falco/internal/results"
	"falco/internal/scheduler"
	"falco/internal/skills"
	"falco/internal/timers"
	"falco/internal/todos"
	"falco/internal/toolpolicy"
	"falco/internal/usage"
	"falco/internal/voice"
	"falco/internal/workers"
	"falco/internal/workspaces"
)

//go:embed static
var staticFiles embed.FS

const (
	// DefaultMaxBodyBytes bounds every API request body.
	DefaultMaxBodyBytes = 64 << 10
	// requestHeader and csrfHeader match the names the auth handler uses.
	requestHeader = "X-Falco-Request"
	csrfHeader    = "X-Falco-CSRF"
	// maxStreams bounds simultaneous live chat connections.
	maxStreams = 8
	// maxConcurrentTests bounds simultaneous model capability tests.
	maxConcurrentTests = 2
)

// Config holds the server's own settings.
type Config struct {
	// Origin is the exact browser origin, such as http://127.0.0.1:8484.
	// HTTP origins are accepted only for loopback. HTTPS terminates here
	// unless BehindProxy is set.
	Origin string
	// BehindProxy serves HTTP only from the configured TCP peer, or from
	// loopback peers when ProxyIP is zero.
	BehindProxy bool
	ProxyIP     netip.Addr
	// Version is the release version of the running binary, stamped at build
	// time ("dev" for development builds); GET /api/version reports it.
	Version string
	// MaxBodyBytes bounds request bodies; zero means DefaultMaxBodyBytes.
	MaxBodyBytes int64
}

// Deps are the core components the web layer drives. All fields except
// Catalog and Waker are required.
type Deps struct {
	DB      *sql.DB
	Auth    *auth.Store
	Config  *appconfig.Store
	Plugins *plugins.Store
	// Store and StoreClient are optional; without them the plugin store
	// endpoints return 501.
	Store       *pluginstore.Store
	StoreClient StoreListing
	// Records is optional; without it the plugin data panel shows nothing.
	Records      *records.Store
	Resolver     *inference.Resolver
	Catalog      *inference.Catalog
	Instructions *instructions.Store
	Skills       *skills.Store
	Policy       *toolpolicy.Store
	MCP          *mcpclient.Client
	Calendar     *calendar.Client
	Channel      *channel.Client
	// Reading is optional; without it the web-reading endpoints are off.
	Reading *reading.Client
	// Receiver is optional; it supplies each account's latest receive error.
	Receiver *channel.Receiver
	Timers   *timers.Service
	// Bundled is optional; without it no bundled plugins are offered.
	Bundled *bundled.Catalog
	Gateway *orchestrator.Gateway
	Loop    ChatLoop
	// Deletions runs chat deletions in the background (optional; without it bulk delete is off).
	Deletions *deletion.Service
	Results   *results.Store
	// Artifacts serves generated images and audio (optional; without it none are served).
	Artifacts *artifacts.Store
	// Cards serves card frames and saved card templates; it may be nil.
	Cards *cards.Service
	// Memory serves the Memory settings page; it may be nil.
	Memory *memory.Service
	// Todos serves the To-dos page API; it may be nil.
	Todos *todos.Service
	// Attachments stores files attached to chat messages (optional; without it uploads are refused).
	Attachments *attachments.Store
	// Refs describes stored items as cards for the chat (optional; without it none are shown).
	Refs *refs.Registry
	// Usage is optional; without it the usage endpoint reports nothing.
	Usage *usage.Store
	// Backups is optional; without it the backup endpoints return 501.
	Backups *backup.Service
	// Restart is optional; without it the restart endpoint returns 501. It
	// asks the process to shut down gracefully and start itself again.
	Restart func()
	// Autopilot is optional; without it the chat has no autopilot switch.
	Autopilot *autopilot.Store
	// Embed is the search index (optional; without it its settings page is empty).
	Embed   *embedsvc.Service
	Workers *workers.Store
	// Workspaces groups conversations and holds their instructions.
	Workspaces *workspaces.Store
	// Library holds the user's reference files (optional; without it the page is absent).
	Library *library.Store
	// OwnerFiles is optional; without it file browsing returns 501.
	OwnerFiles OwnerFiles
	// OwnerFileMutations is optional; without it move and delete return 501.
	OwnerFileMutations OwnerFileMutations
	// FileConnector tests and connects file accounts; without it adding file accounts returns 501.
	FileConnector FileConnector
	// FileAccountStatus is optional; without it checks and tool status are unavailable.
	FileAccountStatus FileAccountStatus
	Waker             *scheduler.Waker
	Hub               *Hub
	// AutoTitle is optional. It is called with a chat that has no title and its
	// first message, and may name the chat in the background.
	AutoTitle func(conversationID, firstMessage string)
	// Redactor returns the current known-secret redactor (nil means unavailable).
	Redactor func() *redact.Redactor
	// Voice is optional; without it voice mode and the Voice settings are off.
	Voice *voice.Service
	// Reload is optional. It applies saved model, limit, skill and tool settings
	// to the running components, so no restart is needed.
	Reload func(ctx context.Context)
	// PluginCheck is optional. It loads plugin code in the sandbox without
	// running it, to vet a plugin the user is adding.
	PluginCheck func(ctx context.Context, code string) error
	// PluginModuleCheck is optional. It loads a browser voice module the way
	// the voice frame loads it, to vet the module of a plugin the user is
	// adding. kind is the kind the plugin's metadata declares ("tts"/"stt").
	PluginModuleCheck func(ctx context.Context, code, kind string) error
}

// ChatLoop is what the chat endpoints need from the orchestrator. The
// application supplies an implementation that can swap the loop when
// settings change.
type ChatLoop interface {
	Status(ctx context.Context, id string) (orchestrator.RunStatus, error)
	History(ctx context.Context, id string, after int64, limit int) ([]orchestrator.ConversationMessage, error)
	ResolveUncertain(ctx context.Context, id, note string) error
	PendingConversations(ctx context.Context) ([]string, error)
	// Stop cancels the run in progress and reports whether one was active.
	Stop(id string) bool
	SetTitle(ctx context.Context, id, title string) error
	Delete(ctx context.Context, id string) error
	Rewind(ctx context.Context, id string, turn int64) (string, error)
}

// Server is the HTTP application.
type Server struct {
	cfg           Config
	d             Deps
	origin        string
	secure        bool
	cookie        string
	hosts         map[string]bool
	authHandler   http.Handler
	handler       http.Handler
	streams       chan struct{}
	tests         chan struct{}
	fileTransfers chan struct{}
	reviewKey     [32]byte
	// started is when this process began serving; the UI compares it across a
	// restart to know the new process is the one answering.
	started time.Time
	// staging holds reviewed plugin uploads until the user decides.
	staging *pluginpkg.Staging
	// registryStaging holds reviewed store downloads until the user decides.
	registryStaging *pluginpkg.Staging
}

// New validates the configuration and builds the server.
func New(cfg Config, d Deps) (*Server, error) {
	if d.DB == nil || d.Auth == nil || d.Config == nil || d.Plugins == nil || d.Resolver == nil ||
		d.Instructions == nil || d.Skills == nil || d.Policy == nil || d.MCP == nil || d.Calendar == nil || d.Channel == nil || d.Timers == nil || d.Gateway == nil ||
		d.Loop == nil || d.Results == nil || d.Workers == nil || d.Workspaces == nil || d.Hub == nil || d.Redactor == nil {
		return nil, errors.New("web: missing dependency")
	}
	if cfg.MaxBodyBytes <= 0 {
		cfg.MaxBodyBytes = DefaultMaxBodyBytes
	}
	var ah http.Handler
	var err error
	origin := cfg.Origin
	if cfg.BehindProxy {
		cfg.ProxyIP = cfg.ProxyIP.Unmap()
		ah, origin, err = auth.NewProxyHTTPHandler(d.Auth, origin, cfg.ProxyIP)
	} else {
		ah, err = auth.NewHTTPHandler(d.Auth, origin)
	}
	if err != nil {
		return nil, err
	}
	u, _ := url.Parse(origin) // already validated by the auth handler
	s := &Server{
		cfg: cfg, d: d, origin: u.Scheme + "://" + u.Host, secure: u.Scheme == "https",
		hosts: map[string]bool{}, authHandler: ah,
		streams: make(chan struct{}, maxStreams), tests: make(chan struct{}, maxConcurrentTests),
		fileTransfers:   make(chan struct{}, 2),
		started:         time.Now(),
		staging:         pluginpkg.NewStaging(uploadTTL, uploadMax),
		registryStaging: pluginpkg.NewStaging(uploadTTL, uploadMax),
	}
	if _, err := rand.Read(s.reviewKey[:]); err != nil {
		return nil, fmt.Errorf("web: initialize review key: %w", err)
	}
	if err := initUIState(context.Background(), d.DB); err != nil {
		return nil, fmt.Errorf("web: prepare notifications: %w", err)
	}
	s.cookie = auth.CookieName(s.secure)
	s.hosts[strings.ToLower(u.Host)] = true
	if u.Port() == "" {
		port := "80"
		if s.secure {
			port = "443"
		}
		s.hosts[strings.ToLower(net.JoinHostPort(u.Hostname(), port))] = true
	}
	s.handler = s.routes()
	return s, nil
}

// Handler returns the complete HTTP handler.
func (s *Server) Handler() http.Handler { return s.handler }

// routes wires every path. Static files and the auth bootstrap are the only
// paths reachable without a session; everything under /api/ requires one.
func (s *Server) routes() http.Handler {
	root := http.NewServeMux()
	static, _ := fs.Sub(staticFiles, "static")
	root.Handle("/", s.staticHandler(http.FileServerFS(static)))
	s.voiceAssetRoutes(root)
	// The OAuth callback arrives as a plain browser redirect from the
	// provider, so it sits outside the session API; the state nonce is its
	// credential and checkAuthority restricts it to the configured host.
	root.HandleFunc("GET "+plugins.OAuthCallbackPath, s.oauthCallback)
	root.HandleFunc("GET /api/auth/state", s.authState)
	root.Handle("/api/auth/", http.StripPrefix("/api/auth", s.sameOriginAPI(s.authHandler)))

	api := http.NewServeMux()
	s.modelRoutes(api)
	s.settingsRoutes(api)
	s.mcpRoutes(api)
	s.calendarRoutes(api)
	s.readingRoutes(api)
	s.fileAccountRoutes(api)
	s.ownerFileRoutes(api)
	s.channelRoutes(api)
	s.contactRoutes(api)
	s.approvalRoutes(api)
	s.pluginRoutes(api)
	s.storeRoutes(api)
	s.recordsRoutes(api)
	s.adapterRoutes(api)
	s.chatRoutes(api)
	s.embedRoutes(api)
	s.workspaceRoutes(api)
	if s.d.Library != nil {
		s.libraryRoutes(api)
	}
	s.taskRoutes(api)
	s.artifactRoutes(api)
	s.cardRoutes(api)
	s.memoryRoutes(api)
	s.todosRoutes(api)
	s.attachmentRoutes(api)
	s.refRoutes(api)
	s.usageRoutes(api)
	s.backupRoutes(api)
	s.restartRoutes(api)
	s.versionRoutes(api)
	s.notifyRoutes(api)
	s.voiceRoutes(api)
	api.HandleFunc("GET /api/status", s.status)
	root.Handle("/api/", s.requireSession(api))
	return s.secureHeaders(s.checkAuthority(root))
}

// staticHandler serves only the known UI files so no other path leaks.
func (s *Server) staticHandler(files http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		switch r.URL.Path {
		case "/", "/index.html", "/app.js", "/app.css", "/ui.js", "/ui-components.js", "/ui-records.js", "/ui-listbox.js", "/ui-format.js", "/ui-dialogs.js", "/ui-markdown.js", "/artifacts.js", "/refs.js", "/cards.js", "/chat-list.js", "/workspaces.js", "/chat-steps.js", "/chat.js", "/settings-common.js", "/settings-agent.js", "/settings-models.js", "/settings-providers.js", "/settings-workers.js", "/settings-tools.js", "/settings-accounts.js", "/settings-reading.js", "/settings-file-accounts.js", "/settings-plugins.js", "/settings-skills.js", "/settings-usage.js", "/settings-updates.js", "/settings-advanced.js", "/settings-search.js", "/settings-memory.js", "/settings-backup.js", "/settings-voice.js", "/settings-voice-model.js", "/settings-voice-remote.js", "/voice-protocol.js", "/voice-client.js", "/voice-speaker.js", "/voice-bench.js", "/voice-chat.js", "/settings.js", "/tasks.js", "/pages.js", "/notes.js", "/library.js", "/files.js", "/todos.js":
			files.ServeHTTP(w, r)
		default:
			http.NotFound(w, r)
		}
	})
}

// secureHeaders sets the browser protections on every response. The CSP allows
// only this origin's files, no inline script or style, and no framing.
func (s *Server) secureHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self'; media-src 'self'; connect-src 'self'; frame-src 'self'; "+
			"base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
		h.Set("Permissions-Policy", "camera=(), microphone=(self), geolocation=()")
		h.Set("Cache-Control", "no-store")
		if s.secure {
			h.Set("Strict-Transport-Security", "max-age=31536000")
		}
		next.ServeHTTP(w, r)
	})
}

// checkAuthority rejects requests addressed to any host other than the
// configured one (which blocks DNS rebinding) or over the wrong transport.
func (s *Server) checkAuthority(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		transportOK := (r.TLS != nil) == s.secure
		if s.cfg.BehindProxy {
			transportOK = auth.ProxyHTTPAllowed(r, s.cfg.ProxyIP)
		}
		if !s.hosts[strings.ToLower(r.Host)] || !transportOK {
			http.Error(w, "invalid request authority", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// sameOriginAPI requires the marker header and a same-origin browser context.
// Browsers cannot add the marker header cross-site without a CORS preflight,
// which this server never approves.
func (s *Server) sameOriginAPI(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.sameOriginOK(r) {
			http.Error(w, "same-origin request required", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// cardFramePath reports whether a path is /api/conversations/{id}/cards/{id}/frame.
func cardFramePath(p string) bool {
	rest, ok := strings.CutPrefix(p, "/api/conversations/")
	parts := strings.Split(rest, "/")
	return ok && len(parts) == 4 && parts[1] == "cards" && parts[3] == "frame" && parts[0] != "" && parts[2] != ""
}

// backupDownloadPath reports whether a path is /api/backups/{name}/download.
func backupDownloadPath(p string) bool {
	rest, ok := strings.CutPrefix(p, "/api/backups/")
	parts := strings.Split(rest, "/")
	return ok && len(parts) == 2 && parts[0] != "" && parts[1] == "download"
}

// mediaFetch permits same-origin browser media and file links (artifacts,
// attachments, Library content, card frames and backup downloads), which
// cannot add the API marker header. The session gate still applies.
func (s *Server) mediaFetch(r *http.Request) bool {
	libraryContent := strings.HasPrefix(r.URL.Path, "/api/library/") && strings.HasSuffix(r.URL.Path, "/content") &&
		!strings.Contains(strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/library/"), "/content"), "/")
	return r.Method == http.MethodGet && (strings.HasPrefix(r.URL.Path, "/api/artifacts/") || cardFramePath(r.URL.Path) || strings.HasPrefix(r.URL.Path, "/api/attachments/") || libraryContent || backupDownloadPath(r.URL.Path)) &&
		r.Header.Get("Sec-Fetch-Site") == "same-origin"
}

// sameOriginOK checks the marker header, Origin and Fetch Metadata headers.
func (s *Server) sameOriginOK(r *http.Request) bool {
	if v := r.Header.Values(requestHeader); (len(v) != 1 || v[0] != "1") && !s.mediaFetch(r) {
		return false
	}
	origins := r.Header.Values("Origin")
	unsafe := r.Method != http.MethodGet && r.Method != http.MethodHead
	if len(origins) > 1 || (len(origins) == 1 && origins[0] != s.origin) || (unsafe && len(origins) != 1) {
		return false
	}
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" && site != "none" {
		return false
	}
	return true
}

// requireSession is the gate for every /api/ endpoint: same-origin checks, a
// valid session cookie and, for anything that changes state, the CSRF token.
func (s *Server) requireSession(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.sameOriginOK(r) {
			http.Error(w, "same-origin request required", http.StatusForbidden)
			return
		}
		cookies := r.CookiesNamed(s.cookie)
		if len(cookies) != 1 {
			http.Error(w, "unauthenticated", http.StatusUnauthorized)
			return
		}
		token := cookies[0].Value
		if err := s.d.Auth.CheckSession(r.Context(), token); err != nil {
			if errors.Is(err, auth.ErrInvalidSession) {
				http.Error(w, "unauthenticated", http.StatusUnauthorized)
			} else {
				http.Error(w, "authentication unavailable", http.StatusInternalServerError)
			}
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			got := r.Header.Values(csrfHeader)
			if len(got) != 1 || !hmac.Equal([]byte(got[0]), []byte(auth.CSRFToken(token))) {
				http.Error(w, "invalid CSRF token", http.StatusForbidden)
				return
			}
		}
		limit := s.cfg.MaxBodyBytes
		if l := uploadBodyLimit(r.URL.Path); l > 0 && r.Method == http.MethodPost {
			limit = l
		}
		if r.Method == http.MethodPost && ownerUploadPath(r.URL.Path) {
			limit = ownerTransferLimit + 1
		}
		r.Body = http.MaxBytesReader(w, r.Body, limit)
		if r.Method != http.MethodGet && r.Method != http.MethodHead && s.d.Reload != nil && configPath(r.URL.Path) {
			w = &reloadWriter{ResponseWriter: w, reload: func() { s.d.Reload(r.Context()) }}
		}
		next.ServeHTTP(w, r)
	})
}

// configPath reports whether a path changes settings that running components use.
func configPath(p string) bool {
	for _, prefix := range []string{"/api/providers", "/api/roles", "/api/models/context-window", "/api/worker-models", "/api/settings/", "/api/skills/", "/api/mcp", "/api/calendars", "/api/file-accounts", "/api/channels"} {
		if strings.HasPrefix(p, prefix) {
			return true
		}
	}
	return false
}

// reloadWriter applies saved settings just before a successful reply is sent,
// so a client that sees success also sees the new behaviour.
type reloadWriter struct {
	http.ResponseWriter
	reload func()
	done   bool
}

// WriteHeader runs the reload once for a success status, then sends the header.
func (w *reloadWriter) WriteHeader(code int) {
	if !w.done {
		w.done = true
		if code < 300 {
			w.reload()
		}
	}
	w.ResponseWriter.WriteHeader(code)
}

// Write makes sure the header (and so the reload) comes first.
func (w *reloadWriter) Write(b []byte) (int, error) {
	if !w.done {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(b)
}

// Unwrap lets http.ResponseController reach the real writer.
func (w *reloadWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// authState tells the login page whether first-run setup is still needed.
func (s *Server) authState(w http.ResponseWriter, r *http.Request) {
	if !s.sameOriginOK(r) {
		http.Error(w, "same-origin request required", http.StatusForbidden)
		return
	}
	ok, err := s.d.Auth.HasAdministrator(r.Context())
	if err != nil {
		s.fail(w, http.StatusInternalServerError, "authentication unavailable")
		return
	}
	s.json(w, http.StatusOK, map[string]bool{"setup_required": !ok})
}

// Serve runs the server on ln until ctx ends, then shuts down gracefully.
// When certFile is set the listener serves HTTPS. Live streams are ended by
// cancelling the base context before the graceful wait.
func (s *Server) Serve(ctx context.Context, ln net.Listener, certFile, keyFile string) error {
	if s.cfg.BehindProxy && (certFile != "" || keyFile != "") {
		return errors.New("-behind-proxy cannot be used with -tls-cert or -tls-key")
	}
	baseCtx, cancelBase := context.WithCancel(context.Background())
	defer cancelBase()
	srv := &http.Server{
		Handler: s.handler, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second,
		IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 32 << 10,
		BaseContext: func(net.Listener) context.Context { return baseCtx },
	}
	errc := make(chan error, 1)
	go func() {
		if certFile != "" {
			errc <- srv.ServeTLS(ln, certFile, keyFile)
		} else {
			errc <- srv.Serve(ln)
		}
	}()
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	cancelBase()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		_ = srv.Close()
	}
	if err := <-errc; err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// IsLoopbackAddr reports whether a listen address binds only to loopback.
func IsLoopbackAddr(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// intParam reads a bounded integer query parameter with a default.
func intParam(r *http.Request, name string, def, min, max int) int {
	v := r.URL.Query().Get(name)
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return def
	}
	return min + clamp(n-min, 0, max-min)
}

// clamp limits n to the range [lo, hi].
func clamp(n, lo, hi int) int {
	if n < lo {
		return lo
	}
	if n > hi {
		return hi
	}
	return n
}

// errText formats an error for the user without secrets: error text from the
// core may mention a URL or host but never stored secret values, and it is
// passed through the redactor anyway.
func (s *Server) errText(err error) string {
	return s.redact(fmt.Sprint(err))
}
