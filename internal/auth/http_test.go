// These tests cover the HTTP authentication boundary and its request limits.
package auth

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeHTTPStore lets the tests control failure and blocking behavior.
type fakeHTTPStore struct {
	setup  func(context.Context, string) error
	login  func(context.Context, string) (string, error)
	check  func(context.Context, string) error
	revoke func(context.Context, string) error
}

// Setup delegates to the test's setup operation.
func (s fakeHTTPStore) Setup(ctx context.Context, password string) error {
	return s.setup(ctx, password)
}

// Login delegates to the test's login operation.
func (s fakeHTTPStore) Login(ctx context.Context, password string) (string, error) {
	return s.login(ctx, password)
}

// CheckSession delegates to the test's session check.
func (s fakeHTTPStore) CheckSession(ctx context.Context, token string) error {
	return s.check(ctx, token)
}

// RevokeSession delegates to the test's revocation operation.
func (s fakeHTTPStore) RevokeSession(ctx context.Context, token string) error {
	return s.revoke(ctx, token)
}

// authRequest builds a same-origin request as a browser client would.
func authRequest(method, origin, path, body string) *http.Request {
	r := httptest.NewRequest(method, origin+path, strings.NewReader(body))
	r.Header.Set(requestHeader, "1")
	if method == http.MethodPost {
		r.Header.Set("Origin", origin)
	}
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	return r
}

// perform sends a request to the handler and collects its response.
func perform(h http.Handler, r *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

// TestHTTPOriginConfiguration rejects insecure or ambiguous configured origins.
func TestHTTPOriginConfiguration(t *testing.T) {
	store, _ := testStore(t)
	for _, origin := range []string{
		"", "http://example.com", "http://localhost.evil", "http://user@localhost",
		"https://example.com/path", "https://example.com?", "https://example.com/#fragment",
		"https://example.com:invalid", "https://example.com:65536", "https://example.com:0",
		"ftp://localhost", "http://[fe80::1%25lo]",
	} {
		if _, err := NewHTTPHandler(store, origin); err == nil {
			t.Errorf("accepted origin %q", origin)
		}
	}
	if _, err := NewHTTPHandler(nil, "http://localhost"); err == nil {
		t.Fatal("accepted nil store")
	}
	for _, origin := range []string{"http://localhost:8080", "http://127.0.0.1:8080", "http://[::1]:8080", "https://example.com"} {
		if _, err := NewHTTPHandler(store, origin); err != nil {
			t.Errorf("rejected origin %q: %v", origin, err)
		}
	}
}

// TestProxyHTTPDefaultPeer checks that a wildcard bind still trusts only loopback by default.
func TestProxyHTTPDefaultPeer(t *testing.T) {
	for _, tc := range []struct {
		remote string
		want   bool
	}{
		{"127.0.0.1:1234", true},
		{"[::1]:1234", true},
		{"[::ffff:127.0.0.1]:1234", true},
		{"192.0.2.10:1234", false},
		{"127.0.0.1", false},
	} {
		r := httptest.NewRequest(http.MethodGet, "http://falco.example", nil)
		r.RemoteAddr = tc.remote
		if got := ProxyHTTPAllowed(r, netip.Addr{}); got != tc.want {
			t.Errorf("peer %q: got %t, want %t", tc.remote, got, tc.want)
		}
	}
}

// TestHTTPDefaultPort accepts equivalent default-port authorities.
func TestHTTPDefaultPort(t *testing.T) {
	store := fakeHTTPStore{setup: func(context.Context, string) error { return nil }}
	for _, origin := range []string{"http://localhost:80", "https://example.com:443"} {
		h, err := newHTTPHandler(store, origin)
		if err != nil {
			t.Fatal(err)
		}
		r := authRequest(http.MethodPost, h.origin, "/setup", `{"password":"a longer password"}`)
		r.Host = h.defaultPortHost
		w := perform(h, r)
		if w.Code != http.StatusNoContent {
			t.Fatalf("default port rejected for %s: %d", origin, w.Code)
		}
	}
}

// TestHTTPBoundary rejects forged origins, authority, transport and simple requests.
func TestHTTPBoundary(t *testing.T) {
	store, _ := testStore(t)
	h, err := NewHTTPHandler(store, "http://localhost:8080")
	if err != nil {
		t.Fatal(err)
	}
	origin := "http://localhost:8080"
	cases := []struct {
		name   string
		change func(*http.Request)
	}{
		{"missing origin", func(r *http.Request) { r.Header.Del("Origin") }},
		{"foreign origin", func(r *http.Request) { r.Header.Set("Origin", "http://evil.example") }},
		{"wrong port", func(r *http.Request) { r.Header.Set("Origin", "http://localhost:8081") }},
		{"null origin", func(r *http.Request) { r.Header.Set("Origin", "null") }},
		{"duplicate origin", func(r *http.Request) { r.Header.Add("Origin", origin) }},
		{"missing request header", func(r *http.Request) { r.Header.Del(requestHeader) }},
		{"duplicate request header", func(r *http.Request) { r.Header.Add(requestHeader, "1") }},
		{"foreign host", func(r *http.Request) { r.Host = "evil.example" }},
		{"unexpected TLS", func(r *http.Request) { r.TLS = &tls.ConnectionState{} }},
		{"cross-site metadata", func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") }},
	}
	for _, path := range []string{"/setup", "/login", "/logout"} {
		for _, tc := range cases {
			t.Run(path+"/"+tc.name, func(t *testing.T) {
				r := authRequest(http.MethodPost, origin, path, `{"password":"a longer password"}`)
				tc.change(r)
				w := perform(h, r)
				if w.Code != http.StatusForbidden {
					t.Fatalf("got status %d", w.Code)
				}
				if w.Header().Get("Access-Control-Allow-Origin") != "" || w.Header().Get("Cache-Control") != "no-store" {
					t.Fatal("unsafe response headers")
				}
			})
		}
	}
	r := authRequest(http.MethodPost, origin, "/setup", "password=a+longer+password")
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if w := perform(h, r); w.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("form accepted: %d", w.Code)
	}
	r = authRequest(http.MethodOptions, origin, "/setup", "")
	if w := perform(h, r); w.Code != http.StatusMethodNotAllowed || w.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("preflight accepted: %d", w.Code)
	}
	r = authRequest(http.MethodGet, origin, "/session", "")
	r.Header.Set("Origin", "http://evil.example")
	if w := perform(h, r); w.Code != http.StatusForbidden {
		t.Fatalf("cross-origin session check accepted: %d", w.Code)
	}
	https, err := NewHTTPHandler(store, "https://example.com")
	if err != nil {
		t.Fatal(err)
	}
	r = authRequest(http.MethodPost, "https://example.com", "/login", `{"password":"example"}`)
	r.TLS = nil
	if w := perform(https, r); w.Code != http.StatusForbidden {
		t.Fatalf("HTTPS origin accepted without TLS: %d", w.Code)
	}
}

// TestHTTPSessionLifecycle verifies cookies and session-bound CSRF over each transport.
func TestHTTPSessionLifecycle(t *testing.T) {
	for _, tc := range []struct {
		origin string
		secure bool
		name   string
	}{
		{"http://127.0.0.1:8080", false, "falco_session"},
		{"https://example.com", true, "__Host-falco_session"},
	} {
		t.Run(tc.origin, func(t *testing.T) {
			store, _ := testStore(t)
			now := time.Unix(1_700_000_000, 0)
			store.now = func() time.Time { return now }
			h, err := NewHTTPHandler(store, tc.origin)
			if err != nil {
				t.Fatal(err)
			}
			request := func(method, path, body string, cookie *http.Cookie, csrf string) *httptest.ResponseRecorder {
				r := authRequest(method, tc.origin, path, body)
				if tc.secure {
					r.TLS = &tls.ConnectionState{}
				}
				if cookie != nil {
					r.AddCookie(cookie)
				}
				if csrf != "" {
					r.Header.Set(csrfHeader, csrf)
				}
				return perform(h, r)
			}
			if w := request(http.MethodPost, "/setup", `{"password":"a longer password"}`, nil, ""); w.Code != http.StatusNoContent {
				t.Fatalf("setup: %d", w.Code)
			}
			if w := request(http.MethodPost, "/setup", `{"password":"a longer password"}`, nil, ""); w.Code != http.StatusConflict {
				t.Fatalf("second setup: %d", w.Code)
			}
			if w := request(http.MethodPost, "/login", `{"password":"wrong"}`, nil, ""); w.Code != http.StatusUnauthorized {
				t.Fatalf("wrong password: %d", w.Code)
			}
			login := request(http.MethodPost, "/login", `{"password":"a longer password"}`, nil, "")
			if login.Code != http.StatusNoContent || len(login.Result().Cookies()) != 1 {
				t.Fatalf("login: %d", login.Code)
			}
			cookie := login.Result().Cookies()[0]
			if cookie.Name != tc.name || cookie.Path != "/" || cookie.Domain != "" || !cookie.HttpOnly ||
				cookie.Secure != tc.secure || cookie.SameSite != http.SameSiteStrictMode || cookie.MaxAge != int(sessionLife.Seconds()) {
				t.Fatalf("invalid cookie attributes: %+v", cookie)
			}
			session := request(http.MethodGet, "/session", "", cookie, "")
			var data struct {
				CSRFToken string `json:"csrf_token"`
			}
			if session.Code != http.StatusOK || json.Unmarshal(session.Body.Bytes(), &data) != nil || data.CSRFToken == "" ||
				session.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("session: %d %q", session.Code, session.Body.String())
			}
			secondLogin := request(http.MethodPost, "/login", `{"password":"a longer password"}`, nil, "")
			if secondLogin.Code != http.StatusNoContent || len(secondLogin.Result().Cookies()) != 1 {
				t.Fatalf("second login: %d", secondLogin.Code)
			}
			secondSession := request(http.MethodGet, "/session", "", secondLogin.Result().Cookies()[0], "")
			var other struct {
				CSRFToken string `json:"csrf_token"`
			}
			if secondSession.Code != http.StatusOK || json.Unmarshal(secondSession.Body.Bytes(), &other) != nil || other.CSRFToken == "" {
				t.Fatalf("second session: %d", secondSession.Code)
			}
			if w := request(http.MethodPost, "/logout", "", cookie, ""); w.Code != http.StatusForbidden {
				t.Fatalf("logout without CSRF: %d", w.Code)
			}
			if w := request(http.MethodPost, "/logout", "", cookie, other.CSRFToken); w.Code != http.StatusForbidden {
				t.Fatalf("logout with another session's CSRF: %d", w.Code)
			}
			if w := request(http.MethodGet, "/session", "", cookie, ""); w.Code != http.StatusOK {
				t.Fatalf("failed logout revoked session: %d", w.Code)
			}
			logout := request(http.MethodPost, "/logout", "", cookie, data.CSRFToken)
			if logout.Code != http.StatusNoContent || len(logout.Result().Cookies()) != 1 ||
				logout.Result().Cookies()[0].MaxAge >= 0 || logout.Result().Cookies()[0].Secure != tc.secure {
				t.Fatalf("logout: %d", logout.Code)
			}
			if w := request(http.MethodGet, "/session", "", cookie, ""); w.Code != http.StatusUnauthorized {
				t.Fatalf("revoked session accepted: %d", w.Code)
			}
			now = now.Add(sessionLife)
			secondCookie := secondLogin.Result().Cookies()[0]
			if w := request(http.MethodGet, "/session", "", secondCookie, ""); w.Code != http.StatusUnauthorized {
				t.Fatalf("expired session accepted: %d", w.Code)
			}
			if w := request(http.MethodPost, "/logout", "", secondCookie, other.CSRFToken); w.Code != http.StatusUnauthorized {
				t.Fatalf("expired session logged out: %d", w.Code)
			}
		})
	}
}

// TestHTTPRealTLS exercises the HTTPS cookie flow over an actual TLS listener.
func TestHTTPRealTLS(t *testing.T) {
	store, _ := testStore(t)
	server := httptest.NewUnstartedServer(nil)
	t.Cleanup(server.Close)
	origin := "https://" + server.Listener.Addr().String()
	handler, err := NewHTTPHandler(store, origin)
	if err != nil {
		t.Fatal(err)
	}
	server.Config.Handler = handler
	server.StartTLS()
	client := server.Client()
	client.Jar, err = cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	request := func(method, path, body, csrf string) (*http.Response, []byte) {
		r, err := http.NewRequest(method, origin+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		r.Header.Set(requestHeader, "1")
		if method == http.MethodPost {
			r.Header.Set("Origin", origin)
		}
		if body != "" {
			r.Header.Set("Content-Type", "application/json")
		}
		if csrf != "" {
			r.Header.Set(csrfHeader, csrf)
		}
		res, err := client.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		data, err := io.ReadAll(res.Body)
		if err != nil {
			t.Fatal(err)
		}
		return res, data
	}
	if res, _ := request(http.MethodPost, "/setup", `{"password":"a longer password"}`, ""); res.StatusCode != http.StatusNoContent {
		t.Fatalf("setup: %d", res.StatusCode)
	}
	if res, _ := request(http.MethodPost, "/login", `{"password":"a longer password"}`, ""); res.StatusCode != http.StatusNoContent ||
		len(res.Cookies()) != 1 || !res.Cookies()[0].Secure || res.Cookies()[0].Name != "__Host-falco_session" {
		t.Fatalf("TLS login: %d", res.StatusCode)
	}
	res, body := request(http.MethodGet, "/session", "", "")
	var session struct {
		CSRFToken string `json:"csrf_token"`
	}
	if res.StatusCode != http.StatusOK || json.Unmarshal(body, &session) != nil || session.CSRFToken == "" {
		t.Fatalf("TLS session: %d", res.StatusCode)
	}
	if res, _ := request(http.MethodPost, "/logout", "", session.CSRFToken); res.StatusCode != http.StatusNoContent {
		t.Fatalf("TLS logout: %d", res.StatusCode)
	}
	if res, _ := request(http.MethodGet, "/session", "", ""); res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("TLS session after logout: %d", res.StatusCode)
	}
}

// TestHTTPMalformedRequests checks strict body and cookie handling.
func TestHTTPMalformedRequests(t *testing.T) {
	store, _ := testStore(t)
	h, err := NewHTTPHandler(store, "http://localhost:8080")
	if err != nil {
		t.Fatal(err)
	}
	origin := "http://localhost:8080"
	for _, body := range []string{
		`{}`, `{"password":5}`, `{"password":null}`, `{"password":"x","password":"y"}`,
		`{"password":"x","extra":1}`, `{"password":"x"}{}`, `{"password":"` + strings.Repeat("x", maxAuthBody) + `"}`,
		"{\"password\":\"\xff\"}", `{"password":"\ud800"}`, `{"password":"\udc00"}`,
	} {
		r := authRequest(http.MethodPost, origin, "/setup", body)
		if w := perform(h, r); w.Code != http.StatusBadRequest {
			t.Fatalf("malformed request accepted: %d", w.Code)
		}
	}
	r := authRequest(http.MethodGet, origin, "/session", "")
	r.AddCookie(&http.Cookie{Name: "falco_session", Value: "one"})
	r.AddCookie(&http.Cookie{Name: "falco_session", Value: "two"})
	if w := perform(h, r); w.Code != http.StatusUnauthorized {
		t.Fatalf("duplicate cookie accepted: %d", w.Code)
	}
}

// TestHTTPUnicodePassword preserves valid surrogate pairs through JSON decoding.
func TestHTTPUnicodePassword(t *testing.T) {
	store, _ := testStore(t)
	h, err := NewHTTPHandler(store, "http://localhost:8080")
	if err != nil {
		t.Fatal(err)
	}
	body := `{"password":"` + strings.Repeat(`\ud83d\ude42`, 15) + `"}`
	if w := perform(h, authRequest(http.MethodPost, "http://localhost:8080", "/setup", body)); w.Code != http.StatusNoContent {
		t.Fatalf("unicode setup: %d", w.Code)
	}
	body = `{"password":"` + strings.Repeat("🙂", 15) + `"}`
	if w := perform(h, authRequest(http.MethodPost, "http://localhost:8080", "/login", body)); w.Code != http.StatusNoContent {
		t.Fatalf("unicode login: %d", w.Code)
	}
}

// TestHTTPThrottling bounds attempts across setup and login and recovers after a window.
func TestHTTPThrottling(t *testing.T) {
	store := fakeHTTPStore{
		setup: func(context.Context, string) error { return ErrInvalidPassword },
		login: func(context.Context, string) (string, error) { return "", ErrInvalidCredentials },
	}
	h, err := newHTTPHandler(store, "http://localhost:8080")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1_700_000_000, 0)
	h.now = func() time.Time { return now }
	for i := 0; i < attemptLimit; i++ {
		path, want := "/login", http.StatusUnauthorized
		if i%2 == 0 {
			path, want = "/setup", http.StatusBadRequest
		}
		if w := perform(h, authRequest(http.MethodPost, h.origin, path, `{"password":"example"}`)); w.Code != want {
			t.Fatalf("attempt %d: %d", i, w.Code)
		}
	}
	w := perform(h, authRequest(http.MethodPost, h.origin, "/login", `{"password":"example"}`))
	if w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") == "" {
		t.Fatalf("attempt limit: %d", w.Code)
	}
	now = now.Add(attemptWindow)
	if w := perform(h, authRequest(http.MethodPost, h.origin, "/login", `{"password":"example"}`)); w.Code != http.StatusUnauthorized {
		t.Fatalf("window did not reset: %d", w.Code)
	}
}

// TestHTTPHashConcurrency shares the work limit between setup and login.
func TestHTTPHashConcurrency(t *testing.T) {
	started := make(chan struct{}, maxPasswordWorks)
	release := make(chan struct{})
	block := func() {
		started <- struct{}{}
		<-release
	}
	store := fakeHTTPStore{
		setup: func(context.Context, string) error { block(); return ErrInvalidPassword },
		login: func(context.Context, string) (string, error) { block(); return "", ErrInvalidCredentials },
	}
	h, err := newHTTPHandler(store, "http://localhost:8080")
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for _, path := range []string{"/setup", "/login"} {
		wg.Add(1)
		go func(path string) {
			defer wg.Done()
			perform(h, authRequest(http.MethodPost, h.origin, path, `{"password":"example"}`))
		}(path)
	}
	for i := 0; i < maxPasswordWorks; i++ {
		<-started
	}
	w := perform(h, authRequest(http.MethodPost, h.origin, "/login", `{"password":"example"}`))
	close(release)
	wg.Wait()
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("excess password work accepted: %d", w.Code)
	}
}

// TestHTTPBackendFailures keeps storage errors from issuing or clearing cookies.
func TestHTTPBackendFailures(t *testing.T) {
	store := fakeHTTPStore{
		login:  func(context.Context, string) (string, error) { return "", errors.New("private database detail") },
		check:  func(context.Context, string) error { return nil },
		revoke: func(context.Context, string) error { return errors.New("private database detail") },
	}
	h, err := newHTTPHandler(store, "http://localhost:8080")
	if err != nil {
		t.Fatal(err)
	}
	w := perform(h, authRequest(http.MethodPost, h.origin, "/login", `{"password":"example"}`))
	if w.Code != http.StatusInternalServerError || w.Header().Get("Set-Cookie") != "" || strings.Contains(w.Body.String(), "private") {
		t.Fatalf("login error leaked or issued cookie: %d", w.Code)
	}
	r := authRequest(http.MethodPost, h.origin, "/logout", "")
	r.AddCookie(&http.Cookie{Name: h.cookie, Value: "valid"})
	r.Header.Set(csrfHeader, csrfToken("valid"))
	w = perform(h, r)
	body, _ := io.ReadAll(w.Result().Body)
	if w.Code != http.StatusInternalServerError || w.Header().Get("Set-Cookie") != "" || strings.Contains(string(body), "private") {
		t.Fatalf("logout error leaked or cleared cookie: %d", w.Code)
	}
}
