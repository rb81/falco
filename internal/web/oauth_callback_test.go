// This file tests the OAuth callback route: the provider redirects the
// browser back to this server, the state nonce identifies the pending
// consent, and the code is exchanged server-side. The consent redirect URI
// must be this server's own origin plus the fixed callback path, so the
// login code never goes to an address a plugin chose.
package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"falco/internal/plugins"
	"falco/internal/secrets"
	"falco/internal/skills"
	"falco/internal/storage"
)

// oauthCallbackPlugin is a minimal plugin that declares an oauth block.
const oauthCallbackPlugin = `/*
---
id: oauth-cb
name: OAuth Callback
version: 1.0.0
adapter: calendar
purpose: Test the oauth callback route.
permissions:
  helpers: [http]
  destinations:
    - from_setting: accounts_url
  secret_bindings:
    - setting: refresh_token
      destination:
        from_setting: accounts_url
      header: authorization
  raw_secrets: []
oauth:
  authorization_url: "{accounts_url}/auth"
  token_url: "{accounts_url}/token"
  scope: "s"
  client_id_setting: client_id
  refresh_token_setting: refresh_token
settings:
  - name: client_id
    label: Client ID
    type: string
    required: true
  - name: refresh_token
    label: Refresh Token
    type: secret
  - name: accounts_url
    label: Accounts URL
    type: url
    required: true
---
*/
export default {};`

// TestOAuthCallbackRoute runs the browser round trip against a fake provider:
// consent URL, callback exchange, single-use state, provider error and
// unknown state.
func TestOAuthCallbackRoute(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("linux key storage test")
	}
	ctx := context.Background()
	dir := t.TempDir()
	db, err := storage.Open(ctx, filepath.Join(dir, "falco.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	keyDir := filepath.Join(dir, "keys")
	if err := os.Mkdir(keyDir, 0700); err != nil {
		t.Fatal(err)
	}
	sec, err := secrets.Initialize(ctx, db, filepath.Join(keyDir, "master.key"))
	if err != nil {
		t.Fatal(err)
	}
	store := plugins.NewStore(db, sec, skills.New(db))

	// The fake provider answers the code grant, and refuses it when the
	// redirect URI is not the server's own callback address.
	const origin = "http://127.0.0.1:8484"
	callback := origin + plugins.OAuthCallbackPath
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path != "/token" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if err := r.ParseForm(); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if r.Form.Get("grant_type") != "authorization_code" || r.Form.Get("code") != "ok" ||
			r.Form.Get("client_id") != "cid" || r.Form.Get("redirect_uri") != callback {
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"error":"invalid_request"}`)
			return
		}
		fmt.Fprint(w, `{"access_token":"a1","refresh_token":"r1","expires_in":3600}`)
	}))
	t.Cleanup(provider.Close)

	p, err := store.InstallBuiltIn(ctx, oauthCallbackPlugin)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateInstance(ctx, plugins.CreateInstanceInput{
		ID: "cb", PluginID: p.ID, PluginVersion: p.Version, Name: "CB",
		Enabled: true, Deletable: true, ApprovePermissions: true, ApproveHTTPInsecure: true, ApprovePrivateNet: true,
		Settings: map[string]any{"client_id": "cid", "accounts_url": provider.URL},
	}); err != nil {
		t.Fatal(err)
	}

	s := &Server{cfg: Config{MaxBodyBytes: DefaultMaxBodyBytes}, origin: origin, d: Deps{Plugins: store}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+plugins.OAuthCallbackPath, s.oauthCallback)
	mux.HandleFunc("GET /api/instances/{id}/oauth/url", s.oauthURL)
	get := func(path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		return w
	}

	// The consent endpoint returns the provider URL and the callback address,
	// and the consent URL carries that same address as its redirect URI.
	w := get("/api/instances/cb/oauth/url")
	if w.Code != 200 {
		t.Fatalf("consent url: %d %s", w.Code, w.Body)
	}
	body := w.Body.String()
	if !strings.Contains(body, `"redirect_uri":"`+callback+`"`) {
		t.Fatalf("consent reply carries no callback address: %s", body)
	}
	var reply struct {
		URL string `json:"url"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &reply); err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(reply.URL)
	if err != nil {
		t.Fatal(err)
	}
	if got := u.Query().Get("redirect_uri"); got != callback {
		t.Fatalf("consent redirect_uri = %q, want %q", got, callback)
	}
	state := u.Query().Get("state")
	if state == "" {
		t.Fatalf("consent url carries no state: %s", reply.URL)
	}

	// The provider redirects the browser back with the code: the exchange
	// runs server-side and the page says the account is connected.
	w = get(plugins.OAuthCallbackPath + "?code=ok&state=" + url.QueryEscape(state))
	if w.Code != 200 || !strings.Contains(w.Body.String(), "Account connected") {
		t.Fatalf("callback: %d %s", w.Code, w.Body)
	}
	inst, err := store.GetInstance(ctx, "cb")
	if err != nil {
		t.Fatal(err)
	}
	plugin, err := store.GetPlugin(ctx, inst.PluginID, inst.PluginVersion)
	if err != nil {
		t.Fatal(err)
	}
	if st := store.OAuthStatusOf(inst, plugin); !st.Connected {
		t.Fatal("callback did not store the connection")
	}

	// The state is single-use: replaying the callback fails.
	w = get(plugins.OAuthCallbackPath + "?code=ok&state=" + url.QueryEscape(state))
	if !strings.Contains(w.Body.String(), "Sign-in failed") {
		t.Fatalf("replayed callback: %s", w.Body)
	}

	// A provider error cancels the pending consent: its state no longer
	// exchanges afterwards.
	w = get("/api/instances/cb/oauth/url")
	var reply2 struct {
		URL string `json:"url"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &reply2); err != nil {
		t.Fatal(err)
	}
	u2, _ := url.Parse(reply2.URL)
	state2 := u2.Query().Get("state")
	w = get(plugins.OAuthCallbackPath + "?error=access_denied&state=" + url.QueryEscape(state2))
	if body := w.Body.String(); !strings.Contains(body, "Sign-in failed") || !strings.Contains(body, "access_denied") {
		t.Fatalf("provider error page: %s", body)
	}
	w = get(plugins.OAuthCallbackPath + "?code=ok&state=" + url.QueryEscape(state2))
	if !strings.Contains(w.Body.String(), "Sign-in failed") {
		t.Fatalf("cancelled state still exchanged: %s", w.Body)
	}

	// An unknown state fails closed.
	w = get(plugins.OAuthCallbackPath + "?code=ok&state=bogus")
	if !strings.Contains(w.Body.String(), "Sign-in failed") {
		t.Fatalf("unknown state: %s", w.Body)
	}
}
