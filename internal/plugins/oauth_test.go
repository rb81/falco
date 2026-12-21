// These tests cover the generic OAuth broker: consent URL building, code
// exchange, refresh-token storage, access-token caching and refresh, and the
// destination guard. They run a fake provider token endpoint over loopback.
package plugins

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

// testOAuthPlugin is a minimal plugin that declares an oauth block.
const testOAuthPlugin = `/*
---
id: oauth-test
name: OAuth Test
version: 1.0.0
adapter: calendar
purpose: Test plugin for the oauth broker.
permissions:
  helpers: [http]
  destinations:
    - from_setting: api_base
    - from_setting: accounts_url
  secret_bindings:
    - setting: refresh_token
      destination:
        from_setting: api_base
      header: authorization
  raw_secrets: []
oauth:
  authorization_url: "{accounts_url}/oauth/v2/auth"
  token_url: "{accounts_url}/oauth/v2/token"
  scope: "TestScope"
  redirect_uri: "http://localhost"
  extra_auth_params:
    access_type: "offline"
    prompt: "consent"
  client_id_setting: client_id
  client_secret_setting: client_secret
  refresh_token_setting: refresh_token
settings:
  - name: client_id
    label: Client ID
    type: string
    required: true
  - name: client_secret
    label: Client Secret
    type: secret
    required: true
  - name: refresh_token
    label: Refresh Token
    type: secret
    required: false
  - name: accounts_url
    label: Accounts URL
    type: url
    required: true
  - name: api_base
    label: API Base
    type: url
    required: true
---
*/
export default { async ping(req) { return { ok: true }; } };
`

// fakeOAuthProvider is a fake provider token endpoint. It records every grant
// and answers the authorization-code and refresh-token grants.
type fakeOAuthProvider struct {
	mu       sync.Mutex
	grants   []url.Values
	failNext bool
}

func (f *fakeOAuthProvider) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/oauth/v2/token" || r.Method != http.MethodPost {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	if err := r.ParseForm(); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	f.grants = append(f.grants, r.Form)
	fail := f.failNext
	f.failNext = false
	f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if fail {
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, `{"error":"invalid_grant"}`)
		return
	}
	switch r.Form.Get("grant_type") {
	case "authorization_code":
		if r.Form.Get("code") != "test-code" || r.Form.Get("client_id") != "cid" || r.Form.Get("client_secret") != "csecret" {
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"error":"invalid_request"}`)
			return
		}
		fmt.Fprint(w, `{"access_token":"access-1","refresh_token":"refresh-1","expires_in":3600}`)
	case "refresh_token":
		if r.Form.Get("refresh_token") != "refresh-1" {
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `{"error":"invalid_grant"}`)
			return
		}
		fmt.Fprint(w, `{"access_token":"access-2","expires_in":3600}`)
	default:
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, `{"error":"unsupported_grant_type"}`)
	}
}

func (f *fakeOAuthProvider) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.grants)
}

func (f *fakeOAuthProvider) lastGrant() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.grants) == 0 {
		return ""
	}
	return f.grants[len(f.grants)-1].Get("grant_type")
}

// newOAuthInstance installs the test plugin and creates one instance pointed
// at the fake provider.
func newOAuthInstance(t *testing.T, store *Store, providerURL string) {
	t.Helper()
	ctx := context.Background()
	p, err := store.InstallBuiltIn(ctx, testOAuthPlugin)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateInstance(ctx, CreateInstanceInput{
		ID: "oauth1", PluginID: p.ID, PluginVersion: p.Version, Name: "OAuth account",
		Enabled: true, Deletable: true,
		Settings: map[string]any{
			"client_id":     "cid",
			"client_secret": "csecret",
			"accounts_url":  providerURL,
			"api_base":      providerURL + "/api",
		},
		ApprovePermissions: true, ApproveHTTPInsecure: true, ApprovePrivateNet: true,
	}); err != nil {
		t.Fatal(err)
	}
}

// connect runs the consent flow against the fake provider.
func connect(t *testing.T, store *Store, providerURL, instanceID string) {
	t.Helper()
	ctx := context.Background()
	raw, err := store.OAuthAuthorizationURL(ctx, instanceID)
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	state := u.Query().Get("state")
	if state == "" {
		t.Fatalf("consent url carries no state: %s", raw)
	}
	if err := store.ExchangeOAuthCode(ctx, instanceID, providerURL+"/callback?code=test-code&state="+state); err != nil {
		t.Fatal(err)
	}
}

func TestOAuthConsentURL(t *testing.T) {
	store, _ := newPluginFixture(t)
	provider := &fakeOAuthProvider{}
	srv := httptest.NewServer(provider)
	defer srv.Close()
	newOAuthInstance(t, store, srv.URL)

	raw, err := store.OAuthAuthorizationURL(context.Background(), "oauth1")
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	if u.Host != strings.TrimPrefix(srv.URL, "http://") {
		t.Fatalf("consent url host: %s", raw)
	}
	for k, want := range map[string]string{
		"response_type": "code", "client_id": "cid", "redirect_uri": "http://localhost",
		"scope": "TestScope", "access_type": "offline", "prompt": "consent",
	} {
		if q.Get(k) != want {
			t.Fatalf("consent url %s=%q, want %q", k, q.Get(k), want)
		}
	}
	if q.Get("state") == "" {
		t.Fatal("consent url carries no state")
	}
}

func TestOAuthExchangeCacheAndRefresh(t *testing.T) {
	store, _ := newPluginFixture(t)
	provider := &fakeOAuthProvider{}
	srv := httptest.NewServer(provider)
	defer srv.Close()
	newOAuthInstance(t, store, srv.URL)
	ctx := context.Background()

	// Not connected yet: the runtime config fails with ErrOAuth.
	if _, _, err := store.RuntimeConfig(ctx, "oauth1"); !errors.Is(err, ErrOAuth) {
		t.Fatalf("want ErrOAuth before connect, got %v", err)
	}

	connect(t, store, srv.URL, "oauth1")

	// The refresh token is stored and the status reflects it.
	inst, err := store.GetInstance(ctx, "oauth1")
	if err != nil {
		t.Fatal(err)
	}
	plugin, err := store.GetPlugin(ctx, inst.PluginID, inst.PluginVersion)
	if err != nil {
		t.Fatal(err)
	}
	if st := store.OAuthStatusOf(inst, plugin); !st.Available || !st.Connected {
		t.Fatalf("status after connect: %+v", st)
	}

	// The exchange primed the cache: the runtime config substitutes the access
	// token under the refresh-token setting's name without a new grant.
	call, _, err := store.RuntimeConfig(ctx, "oauth1")
	if err != nil {
		t.Fatal(err)
	}
	if got := call.Secrets["refresh_token"]; got != "access-1" {
		t.Fatalf("injected secret = %q, want access-1", got)
	}
	if provider.count() != 1 {
		t.Fatalf("token endpoint saw %d grants, want 1 (exchange only)", provider.count())
	}

	// Expiring the cache forces a refresh grant on the next call.
	store.oauthMu.Lock()
	delete(store.oauthTokens, "oauth1")
	store.oauthMu.Unlock()
	call, _, err = store.RuntimeConfig(ctx, "oauth1")
	if err != nil {
		t.Fatal(err)
	}
	if got := call.Secrets["refresh_token"]; got != "access-2" {
		t.Fatalf("injected secret after refresh = %q, want access-2", got)
	}
	if provider.count() != 2 || provider.lastGrant() != "refresh_token" {
		t.Fatalf("grants: %d, last %q", provider.count(), provider.lastGrant())
	}
	// The refreshed token is cached too.
	if _, _, err := store.RuntimeConfig(ctx, "oauth1"); err != nil {
		t.Fatal(err)
	}
	if provider.count() != 2 {
		t.Fatalf("cached token caused another grant: %d", provider.count())
	}
}

func TestOAuthExchangeErrors(t *testing.T) {
	store, _ := newPluginFixture(t)
	provider := &fakeOAuthProvider{}
	srv := httptest.NewServer(provider)
	defer srv.Close()
	newOAuthInstance(t, store, srv.URL)
	ctx := context.Background()

	// Unknown state is refused.
	if err := store.ExchangeOAuthCode(ctx, "oauth1", srv.URL+"/callback?code=test-code&state=bogus"); !errors.Is(err, ErrOAuth) {
		t.Fatalf("want ErrOAuth for bad state, got %v", err)
	}
	// A redirect without a code is refused.
	if err := store.ExchangeOAuthCode(ctx, "oauth1", srv.URL+"/callback?state=bogus"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("want ErrInvalid for missing code, got %v", err)
	}
	// A provider error in the redirect is surfaced.
	if err := store.ExchangeOAuthCode(ctx, "oauth1", srv.URL+"/callback?error=access_denied&state=bogus"); !errors.Is(err, ErrOAuth) {
		t.Fatalf("want ErrOAuth for provider error, got %v", err)
	}
	// A state belongs to one instance only and is single-use.
	raw, err := store.OAuthAuthorizationURL(ctx, "oauth1")
	if err != nil {
		t.Fatal(err)
	}
	state := mustState(t, raw)
	if err := store.ExchangeOAuthCode(ctx, "oauth1", srv.URL+"/callback?code=test-code&state="+state); err != nil {
		t.Fatal(err)
	}
	raw2, err := store.OAuthAuthorizationURL(ctx, "oauth1")
	if err != nil {
		t.Fatal(err)
	}
	state2 := mustState(t, raw2)
	if err := store.ExchangeOAuthCode(ctx, "oauth1", srv.URL+"/callback?code=test-code&state="+state); !errors.Is(err, ErrOAuth) {
		t.Fatalf("reused state must fail, got %v", err)
	}
	if err := store.ExchangeOAuthCode(ctx, "oauth1", srv.URL+"/callback?code=test-code&state="+state2); err != nil {
		t.Fatalf("fresh state must work: %v", err)
	}

	// A refused refresh (revoked grant) surfaces ErrOAuth and drops the cache.
	provider.mu.Lock()
	provider.failNext = true
	provider.mu.Unlock()
	store.oauthMu.Lock()
	delete(store.oauthTokens, "oauth1")
	store.oauthMu.Unlock()
	if _, _, err := store.RuntimeConfig(ctx, "oauth1"); !errors.Is(err, ErrOAuth) {
		t.Fatalf("want ErrOAuth on refused refresh, got %v", err)
	}
}

func mustState(t *testing.T, raw string) string {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return u.Query().Get("state")
}

func TestOAuthTokenEndpointMustBeApproved(t *testing.T) {
	store, _ := newPluginFixture(t)
	ctx := context.Background()
	// A plugin whose token URL points outside its declared destinations must
	// never be called by the broker.
	rogue := strings.Replace(testOAuthPlugin,
		`token_url: "{accounts_url}/oauth/v2/token"`,
		`token_url: "https://tokens.example.net/oauth/v2/token"`, 1)
	p, err := store.InstallBuiltIn(ctx, rogue)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateInstance(ctx, CreateInstanceInput{
		ID: "rogue1", PluginID: p.ID, PluginVersion: p.Version, Name: "Rogue",
		Enabled: true, Deletable: true,
		Settings: map[string]any{
			"client_id": "cid", "client_secret": "csecret",
			"accounts_url": "https://accounts.example.com", "api_base": "https://api.example.com",
			"refresh_token": "refresh-1",
		},
		ApprovePermissions: true,
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.RuntimeConfig(ctx, "rogue1"); !errors.Is(err, ErrOAuth) {
		t.Fatalf("want ErrOAuth for unapproved token endpoint, got %v", err)
	}
}

func TestOAuthPendingExpiry(t *testing.T) {
	store, _ := newPluginFixture(t)
	provider := &fakeOAuthProvider{}
	srv := httptest.NewServer(provider)
	defer srv.Close()
	newOAuthInstance(t, store, srv.URL)
	ctx := context.Background()

	raw, err := store.OAuthAuthorizationURL(ctx, "oauth1")
	if err != nil {
		t.Fatal(err)
	}
	state := mustState(t, raw)
	// Age the pending consent past its TTL.
	store.oauthMu.Lock()
	p := store.oauthPending[state]
	p.expires = time.Now().Add(-time.Minute)
	store.oauthPending[state] = p
	store.oauthMu.Unlock()
	if err := store.ExchangeOAuthCode(ctx, "oauth1", srv.URL+"/callback?code=test-code&state="+state); !errors.Is(err, ErrOAuth) {
		t.Fatalf("want ErrOAuth for expired state, got %v", err)
	}
}
