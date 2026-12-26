// This file exposes the authentication core through a standalone HTTP handler.
package auth

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	requestHeader    = "X-Falco-Request"
	csrfHeader       = "X-Falco-CSRF"
	maxAuthBody      = 8192
	attemptLimit     = 10
	attemptWindow    = time.Minute
	maxPasswordWorks = 2
)

// httpStore describes the core operations needed by the HTTP layer.
type httpStore interface {
	Setup(context.Context, string) error
	Login(context.Context, string) (string, error)
	CheckSession(context.Context, string) error
	RevokeSession(context.Context, string) error
}

// httpAuth keeps request limits local and bounded for one handler instance.
type httpAuth struct {
	store           httpStore
	origin          string
	host            string
	defaultPortHost string
	secure          bool
	behindProxy     bool
	proxyIP         netip.Addr
	cookie          string
	workers         chan struct{}
	cross           http.CrossOriginProtection
	mu              sync.Mutex
	start           time.Time
	count           int
	now             func() time.Time
}

// NewHTTPHandler creates an auth handler for one explicit browser origin.
// HTTP origins must use localhost or a loopback IP; HTTPS must terminate here.
func NewHTTPHandler(store *Store, origin string) (http.Handler, error) {
	if store == nil || store.db == nil {
		return nil, errors.New("auth store is required")
	}
	return newHTTPHandler(store, origin)
}

// NewProxyHTTPHandler creates an auth handler for an HTTPS origin served over
// HTTP from the trusted proxy peer and returns the browser's canonical origin.
func NewProxyHTTPHandler(store *Store, origin string, peer netip.Addr) (http.Handler, string, error) {
	if store == nil || store.db == nil {
		return nil, "", errors.New("auth store is required")
	}
	h, err := newHTTPHandler(store, origin)
	if err != nil {
		return nil, "", err
	}
	if !h.secure {
		return nil, "", errors.New("-behind-proxy requires an explicit https -origin")
	}
	h.behindProxy = true
	h.proxyIP = peer.Unmap()
	return h, h.origin, nil
}

// ProxyHTTPAllowed checks the actual TCP peer of a plain HTTP request.
// Forwarding headers do not establish that a request came from the proxy.
func ProxyHTTPAllowed(r *http.Request, peer netip.Addr) bool {
	if r.TLS != nil {
		return false
	}
	remote, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil {
		return false
	}
	ip := remote.Addr().Unmap()
	if peer.IsValid() {
		return ip == peer
	}
	return ip.IsLoopback()
}

// newHTTPHandler validates the origin and prepares shared in-process limits.
func newHTTPHandler(store httpStore, origin string) (*httpAuth, error) {
	u, err := url.Parse(origin)
	if err != nil || u.Opaque != "" || u.User != nil || u.Host == "" ||
		u.Path != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" ||
		(u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return nil, errors.New("origin must be an HTTP(S) scheme and authority")
	}
	if strings.ContainsAny(u.Host, "%\\") || strings.Contains(u.Host, "@") {
		return nil, errors.New("invalid origin host")
	}
	if u.Scheme == "http" {
		ip := net.ParseIP(u.Hostname())
		if !strings.EqualFold(u.Hostname(), "localhost") && (ip == nil || !ip.IsLoopback()) {
			return nil, errors.New("HTTP origin must use a loopback address")
		}
	}
	// Browsers serialize origins with lowercase hostnames and omit default ports.
	host := strings.ToLower(u.Hostname())
	port := u.Port()
	if port != "" {
		number, err := strconv.Atoi(port)
		if err != nil || number < 1 || number > 65535 {
			return nil, errors.New("invalid origin port")
		}
		port = strconv.Itoa(number)
	}
	if port == "80" && u.Scheme == "http" || port == "443" && u.Scheme == "https" {
		port = ""
	}
	if ip := net.ParseIP(host); ip != nil {
		host = ip.String()
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if port != "" {
		host += ":" + port
	}
	secure := u.Scheme == "https"
	cookie := "falco_session"
	if secure {
		cookie = "__Host-falco_session"
	}
	defaultPortHost := ""
	if port == "" {
		defaultPort := "80"
		if secure {
			defaultPort = "443"
		}
		defaultPortHost = host + ":" + defaultPort
	}
	return &httpAuth{
		store: store, origin: u.Scheme + "://" + host, host: host,
		defaultPortHost: defaultPortHost,
		secure:          secure, cookie: cookie, workers: make(chan struct{}, maxPasswordWorks),
		now: time.Now,
	}, nil
}

// ServeHTTP checks the configured origin before dispatching authentication requests.
func (h *httpAuth) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	transportOK := (r.TLS != nil) == h.secure
	if h.behindProxy {
		transportOK = ProxyHTTPAllowed(r, h.proxyIP)
	}
	if (!strings.EqualFold(r.Host, h.host) && (h.defaultPortHost == "" || !strings.EqualFold(r.Host, h.defaultPortHost))) || !transportOK {
		http.Error(w, "invalid request authority", http.StatusForbidden)
		return
	}
	var method string
	switch r.URL.Path {
	case "/setup", "/login", "/logout":
		method = http.MethodPost
	case "/session":
		method = http.MethodGet
	default:
		http.NotFound(w, r)
		return
	}
	if r.Method != method {
		w.Header().Set("Allow", method)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	origins := r.Header.Values("Origin")
	// The host was checked above; normalize an explicit default port for Go's check.
	normalized := *r
	normalized.Host = h.host
	if (method == http.MethodPost && len(origins) != 1) || len(origins) > 1 ||
		(len(origins) == 1 && origins[0] != h.origin) ||
		len(r.Header.Values(requestHeader)) != 1 || r.Header.Get(requestHeader) != "1" ||
		h.cross.Check(&normalized) != nil {
		http.Error(w, "same-origin request required", http.StatusForbidden)
		return
	}
	switch r.URL.Path {
	case "/setup", "/login":
		h.passwordRequest(w, r)
	case "/logout":
		h.logout(w, r)
	case "/session":
		h.session(w, r)
	}
}

// allowAttempt limits setup and login attempts without storing client addresses.
func (h *httpAuth) allowAttempt() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	now := h.now()
	if h.start.IsZero() || now.Before(h.start) || now.Sub(h.start) >= attemptWindow {
		h.start, h.count = now, 0
	}
	if h.count >= attemptLimit {
		return false
	}
	h.count++
	return true
}

// passwordRequest limits and validates credentials before invoking Argon2.
func (h *httpAuth) passwordRequest(w http.ResponseWriter, r *http.Request) {
	if !h.allowAttempt() {
		w.Header().Set("Retry-After", "60")
		http.Error(w, "too many attempts", http.StatusTooManyRequests)
		return
	}
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" || len(r.Header.Values("Content-Type")) != 1 {
		http.Error(w, "JSON required", http.StatusUnsupportedMediaType)
		return
	}
	password, err := readPassword(w, r)
	if err != nil {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return
	}
	select {
	case h.workers <- struct{}{}:
		defer func() { <-h.workers }()
	default:
		http.Error(w, "authentication busy", http.StatusServiceUnavailable)
		return
	}
	if r.URL.Path == "/setup" {
		err = h.store.Setup(r.Context(), password)
		switch {
		case err == nil:
			w.WriteHeader(http.StatusNoContent)
		case errors.Is(err, ErrInvalidPassword):
			http.Error(w, "invalid password", http.StatusBadRequest)
		case errors.Is(err, ErrAlreadySetup):
			http.Error(w, "setup complete", http.StatusConflict)
		default:
			http.Error(w, "authentication unavailable", http.StatusInternalServerError)
		}
		return
	}
	token, err := h.store.Login(r.Context(), password)
	switch {
	case err == nil:
		http.SetCookie(w, h.sessionCookie(token, int(sessionLife.Seconds())))
		w.WriteHeader(http.StatusNoContent)
	case errors.Is(err, ErrInvalidCredentials):
		http.Error(w, "invalid credentials", http.StatusUnauthorized)
	default:
		http.Error(w, "authentication unavailable", http.StatusInternalServerError)
	}
}

// readPassword accepts exactly one JSON password field in a bounded UTF-8 body.
func readPassword(w http.ResponseWriter, r *http.Request) (string, error) {
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxAuthBody))
	if err != nil || !utf8.Valid(data) {
		return "", errors.New("invalid body")
	}
	decoder := json.NewDecoder(strings.NewReader(string(data)))
	first, err := decoder.Token()
	if err != nil || first != json.Delim('{') || !decoder.More() {
		return "", errors.New("invalid object")
	}
	key, err := decoder.Token()
	if err != nil || key != "password" {
		return "", errors.New("invalid field")
	}
	var value json.RawMessage
	if err := decoder.Decode(&value); err != nil || len(value) < 2 || value[0] != '"' || !validUnicodeEscapes(value) || decoder.More() {
		return "", errors.New("invalid password field")
	}
	var password string
	if err := json.Unmarshal(value, &password); err != nil {
		return "", errors.New("invalid password field")
	}
	last, err := decoder.Token()
	if err != nil || last != json.Delim('}') {
		return "", errors.New("invalid object")
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return "", errors.New("trailing data")
	}
	return password, nil
}

// validUnicodeEscapes rejects lone UTF-16 surrogates that JSON would replace.
func validUnicodeEscapes(value []byte) bool {
	for i := 1; i < len(value)-1; i++ {
		if value[i] != '\\' {
			continue
		}
		i++
		if i >= len(value)-1 {
			return false
		}
		if value[i] != 'u' {
			continue
		}
		if i+4 >= len(value)-1 {
			return false
		}
		code, err := strconv.ParseUint(string(value[i+1:i+5]), 16, 16)
		if err != nil {
			return false
		}
		i += 4
		if code >= 0xDC00 && code <= 0xDFFF {
			return false
		}
		if code >= 0xD800 && code <= 0xDBFF {
			if i+6 >= len(value)-1 || value[i+1] != '\\' || value[i+2] != 'u' {
				return false
			}
			low, err := strconv.ParseUint(string(value[i+3:i+7]), 16, 16)
			if err != nil || low < 0xDC00 || low > 0xDFFF {
				return false
			}
			i += 6
		}
	}
	return true
}

// sessionCookie creates a host-only, HTTP-only cookie for the configured transport.
func (h *httpAuth) sessionCookie(token string, maxAge int) *http.Cookie {
	return &http.Cookie{
		Name: h.cookie, Value: token, Path: "/", MaxAge: maxAge,
		HttpOnly: true, Secure: h.secure, SameSite: http.SameSiteStrictMode,
	}
}

// requestToken rejects duplicate cookies instead of choosing an ambiguous value.
func (h *httpAuth) requestToken(r *http.Request) (string, bool) {
	cookies := r.CookiesNamed(h.cookie)
	if len(cookies) != 1 {
		return "", false
	}
	return cookies[0].Value, true
}

// csrfToken derives a session-specific CSRF secret without exposing the bearer.
func csrfToken(token string) string {
	mac := hmac.New(sha256.New, []byte(token))
	mac.Write([]byte("falco/http/csrf/v1"))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// session checks the session and returns its CSRF token without exposing its bearer.
func (h *httpAuth) session(w http.ResponseWriter, r *http.Request) {
	token, ok := h.requestToken(r)
	if !ok {
		http.Error(w, "unauthenticated", http.StatusUnauthorized)
		return
	}
	err := h.store.CheckSession(r.Context(), token)
	switch {
	case err == nil:
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(struct {
			CSRFToken string `json:"csrf_token"`
		}{CSRFToken: csrfToken(token)})
	case errors.Is(err, ErrInvalidSession):
		http.Error(w, "unauthenticated", http.StatusUnauthorized)
	default:
		http.Error(w, "authentication unavailable", http.StatusInternalServerError)
	}
}

// logout validates the session and its CSRF token before revoking the session.
func (h *httpAuth) logout(w http.ResponseWriter, r *http.Request) {
	token, ok := h.requestToken(r)
	if !ok {
		http.Error(w, "unauthenticated", http.StatusUnauthorized)
		return
	}
	if err := h.store.CheckSession(r.Context(), token); err != nil {
		if errors.Is(err, ErrInvalidSession) {
			http.Error(w, "unauthenticated", http.StatusUnauthorized)
		} else {
			http.Error(w, "authentication unavailable", http.StatusInternalServerError)
		}
		return
	}
	if len(r.Header.Values(csrfHeader)) != 1 || !hmac.Equal([]byte(r.Header.Get(csrfHeader)), []byte(csrfToken(token))) {
		http.Error(w, "invalid CSRF token", http.StatusForbidden)
		return
	}
	if err := h.store.RevokeSession(r.Context(), token); err != nil && !errors.Is(err, ErrInvalidSession) {
		http.Error(w, "authentication unavailable", http.StatusInternalServerError)
		return
	}
	http.SetCookie(w, h.sessionCookie("", -1))
	w.WriteHeader(http.StatusNoContent)
}

// CSRFToken returns the CSRF token the HTTP handler issues for a session bearer.
// Other handlers in the same application use it to protect their own endpoints.
func CSRFToken(sessionToken string) string { return csrfToken(sessionToken) }

// CookieName returns the session cookie name used for plain or HTTPS origins.
func CookieName(secure bool) string {
	if secure {
		return "__Host-falco_session"
	}
	return "falco_session"
}

// HasAdministrator reports whether first-run setup has already completed.
func (s *Store) HasAdministrator(ctx context.Context) (bool, error) {
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM auth_admin`).Scan(&n); err != nil {
		return false, err
	}
	return n > 0, nil
}
