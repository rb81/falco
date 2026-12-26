// Tests for the assembled reverse proxy HTTP boundary and session flow.
package app

import (
	"crypto/tls"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
)

// TestProxyMode checks that only the trusted transport reaches the ordinary
// browser and session gates, which retain the public HTTPS origin.
func TestProxyMode(t *testing.T) {
	const origin = "https://falco.example"
	a, err := New(t.Context(), Options{
		DataDir: t.TempDir(), Origin: origin + ":443", BehindProxy: true,
		ProxyIP: netip.MustParseAddr("192.0.2.10"),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()

	const password = `{"password":"a sufficiently long test password"}`
	send := func(method, path, body string, want int, change ...func(*http.Request)) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, "http://falco.example"+path, strings.NewReader(body))
		r.RemoteAddr = "192.0.2.10:1234"
		r.Header.Set("X-Falco-Request", "1")
		// Omit Fetch Metadata to cover the fallback for older browsers.
		if method == http.MethodPost {
			r.Header.Set("Origin", origin)
			r.Header.Set("Content-Type", "application/json")
		}
		for _, f := range change {
			f(r)
		}
		w := httptest.NewRecorder()
		a.Server.Handler().ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s: got %d, want %d: %s", method, path, w.Code, want, w.Body)
		}
		return w
	}

	send("GET", "/", "", 403, func(r *http.Request) { r.Host = "wrong.example" })
	send("GET", "/", "", 403, func(r *http.Request) { r.TLS = &tls.ConnectionState{} })
	send("POST", "/api/auth/setup", password, 403, func(r *http.Request) {
		r.RemoteAddr = "192.0.2.11:1234"
		r.Header.Set("Forwarded", "for=192.0.2.10;proto=https;host=falco.example")
		r.Header.Set("X-Forwarded-For", "192.0.2.10")
		r.Header.Set("X-Forwarded-Proto", "https")
		r.Header.Set("X-Forwarded-Host", "falco.example")
	})
	send("POST", "/api/auth/setup", password, 403, func(r *http.Request) {
		r.Header.Set("Origin", "http://falco.example")
	})
	send("POST", "/api/auth/setup", password, 403, func(r *http.Request) {
		r.Header.Set("Sec-Fetch-Site", "cross-site")
	})
	send("POST", "/api/auth/setup", password, 403, func(r *http.Request) {
		r.Header.Del("X-Falco-Request")
	})
	send("POST", "/api/auth/setup", password, 204)
	login := send("POST", "/api/auth/login", password, 204)
	cookies := login.Result().Cookies()
	if len(cookies) != 1 || cookies[0].Name != "__Host-falco_session" || !cookies[0].Secure ||
		!cookies[0].HttpOnly || cookies[0].SameSite != http.SameSiteStrictMode ||
		cookies[0].Path != "/" || cookies[0].Domain != "" {
		t.Fatal("proxy login did not issue a Secure host-only session cookie")
	}
	if login.Header().Get("Strict-Transport-Security") != "max-age=31536000" {
		t.Fatal("proxied HTTPS response lacks HSTS")
	}
	session := func(r *http.Request) { r.AddCookie(cookies[0]) }
	send("GET", "/api/status", "", 401)
	send("GET", "/api/status", "", 200, session)
	send("POST", "/api/auth/logout", "", 403, session)
	var state struct {
		CSRF string `json:"csrf_token"`
	}
	w := send("GET", "/api/auth/session", "", 200, session)
	if err := json.Unmarshal(w.Body.Bytes(), &state); err != nil || state.CSRF == "" {
		t.Fatal("session response lacks a CSRF token")
	}
	send("POST", "/api/auth/logout", "", 204, session, func(r *http.Request) {
		r.Header.Set("X-Falco-CSRF", state.CSRF)
	})
	send("GET", "/api/status", "", 401, session)
}
