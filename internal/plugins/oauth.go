// This file is the generic OAuth 2.0 broker. Any plugin whose metadata
// declares an oauth block gets its consent URL built here, its authorization
// code exchanged here, and its tokens managed here: the refresh token stays
// encrypted in the secrets store, the access token lives in a bounded
// in-memory cache, and RuntimeConfig substitutes the current access token
// under the refresh-token setting's name so the plugin's ordinary secret
// binding injects a Bearer header. Plugin code never sees a credential, and
// no provider is named anywhere in this file. Refreshes run outside the store
// mutex under a per-instance lock, and each cached access token is tied to
// the refresh token it was derived from.
package plugins

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"falco/internal/httpegress"
	"falco/internal/pluginrt"
	"falco/internal/secrets"
)

// ErrOAuth means the OAuth connection is missing, expired or revoked. The
// user reconnects the account in Settings; adapters map this to their own
// authentication error.
var ErrOAuth = errors.New("plugins: oauth connection failed or expired; reconnect the account in Settings")

// oauthPendingTTL bounds how long a consent state stays valid.
const oauthPendingTTL = 10 * time.Minute

// OAuthCallbackPath is the fixed path the provider redirects the browser to
// after consent. The web layer serves it, and the consent URL carries the
// server's own origin plus this path, so the authorization code returns only
// to the Falco server the user is looking at — never to a host a plugin
// declared.
const OAuthCallbackPath = "/oauth/callback"

// oauthExpirySkew refreshes an access token this long before it expires.
const oauthExpirySkew = 60 * time.Second

// oauthTokenTimeout bounds one broker call to the provider token endpoint. It
// is deliberately short so a hanging endpoint cannot stall the caller for
// long; the refresh runs outside the store lock, so it never stalls other
// store operations either. It is a variable so tests can shorten it; tests
// that change it must not use t.Parallel and must restore it before the test
// ends.
var oauthTokenTimeout = 10 * time.Second

// oauthPending is one consent in flight: the PKCE verifier and redirect URI
// the exchange must reuse, and when the state stops being accepted.
type oauthPending struct {
	instanceID  string
	verifier    string
	redirectURI string
	expires     time.Time
}

// oauthCachedToken is a cached access token with its expiry and the hash of
// the refresh token it was derived from, so a rotated or reconnected account
// never receives an earlier account's token.
type oauthCachedToken struct {
	access      string
	expiry      time.Time
	refreshHash [sha256.Size]byte
}

// oauthRefreshLock serializes the token refreshes of one instance and retires
// itself once no caller holds or waits for it.
type oauthRefreshLock struct {
	mu    sync.Mutex
	users int
}

// lockOAuthRefresh takes the per-instance refresh lock and returns a release
// function. A slow provider endpoint therefore stalls only this instance's
// refreshes, never another instance's or the whole store.
func (s *Store) lockOAuthRefresh(instanceID string) func() {
	s.oauthRefreshMu.Lock()
	if s.oauthRefreshLocks == nil {
		s.oauthRefreshLocks = make(map[string]*oauthRefreshLock)
	}
	l := s.oauthRefreshLocks[instanceID]
	if l == nil {
		l = &oauthRefreshLock{}
		s.oauthRefreshLocks[instanceID] = l
	}
	l.users++
	s.oauthRefreshMu.Unlock()
	l.mu.Lock()
	return func() {
		l.mu.Unlock()
		s.oauthRefreshMu.Lock()
		l.users--
		if l.users == 0 {
			delete(s.oauthRefreshLocks, instanceID)
		}
		s.oauthRefreshMu.Unlock()
	}
}

// OAuthStatus reports whether an instance's plugin uses the broker and
// whether a refresh token is stored for it.
type OAuthStatus struct {
	Available bool
	Connected bool
}

// OAuthStatusOf reports the broker status of one instance.
func (s *Store) OAuthStatusOf(inst Instance, plugin Plugin) OAuthStatus {
	if plugin.Meta.OAuth == nil {
		return OAuthStatus{}
	}
	connected := false
	for _, name := range inst.ConfiguredSecrets {
		if name == plugin.Meta.OAuth.RefreshTokenSetting {
			connected = true
			break
		}
	}
	return OAuthStatus{Available: true, Connected: connected}
}

// resolveOAuthTemplate replaces {setting} placeholders with the instance's
// setting values. It makes a single pass over the original template: each
// placeholder is substituted once and substituted values are inserted
// verbatim, never rescanned, so a value that itself contains braces (a self
// or mutual reference) cannot spin forever. Validation already ensured every
// placeholder names a declared non-secret setting.
func resolveOAuthTemplate(tmpl string, settings map[string]any) string {
	var b strings.Builder
	b.Grow(len(tmpl))
	rest := tmpl
	for {
		i := strings.Index(rest, "{")
		if i < 0 {
			b.WriteString(rest)
			return b.String()
		}
		j := strings.Index(rest[i:], "}")
		if j < 0 {
			b.WriteString(rest)
			return b.String()
		}
		b.WriteString(rest[:i])
		val, _ := settings[rest[i+1:i+j]].(string)
		b.WriteString(val)
		rest = rest[i+j+1:]
	}
}

// oauthSettingString reads one plain setting as a trimmed string.
func oauthSettingString(settings map[string]any, name string) string {
	if name == "" {
		return ""
	}
	v, _ := settings[name].(string)
	return strings.TrimSpace(v)
}

// randomToken returns n random bytes, hex or base64url encoded.
func randomToken(n int, encoding string) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	if encoding == "hex" {
		return hex.EncodeToString(b), nil
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// oauthInstance loads an instance and its plugin and requires an oauth block.
func (s *Store) oauthInstance(ctx context.Context, instanceID string) (Instance, Plugin, error) {
	inst, err := s.GetInstance(ctx, instanceID)
	if err != nil {
		return Instance{}, Plugin{}, err
	}
	plugin, err := s.GetPlugin(ctx, inst.PluginID, inst.PluginVersion)
	if err != nil {
		return Instance{}, Plugin{}, err
	}
	if plugin.Meta.OAuth == nil {
		return Instance{}, Plugin{}, fmt.Errorf("%w: plugin does not use oauth", ErrInvalid)
	}
	if !inst.Enabled || inst.ApprovedDigest != inst.PluginDigest {
		return Instance{}, Plugin{}, ErrUnapproved
	}
	return inst, plugin, nil
}

// OAuthAuthorizationURL builds the provider consent URL for an instance whose
// plugin declares an oauth block. redirectURI is where the provider sends the
// browser after consent — the caller passes the server's own origin plus
// OAuthCallbackPath, so a plugin never chooses where the login code returns.
// The call records a one-time state nonce (and PKCE verifier when declared)
// that the exchange must present, which protects the flow against forged
// redirects.
func (s *Store) OAuthAuthorizationURL(ctx context.Context, instanceID, redirectURI string) (string, error) {
	inst, plugin, err := s.oauthInstance(ctx, instanceID)
	if err != nil {
		return "", err
	}
	o := plugin.Meta.OAuth
	clientID := oauthSettingString(inst.Settings, o.ClientIDSetting)
	if clientID == "" {
		return "", fmt.Errorf("%w: the oauth client id setting is empty", ErrInvalid)
	}
	if redirectURI == "" {
		return "", fmt.Errorf("%w: the oauth redirect uri is empty", ErrInvalid)
	}
	state, err := randomToken(16, "hex")
	if err != nil {
		return "", err
	}
	pending := oauthPending{
		instanceID:  instanceID,
		redirectURI: redirectURI,
		expires:     time.Now().Add(oauthPendingTTL),
	}
	q := url.Values{}
	q.Set("response_type", "code")
	q.Set("client_id", clientID)
	q.Set("redirect_uri", redirectURI)
	q.Set("scope", o.Scope)
	q.Set("state", state)
	for k, v := range o.ExtraAuthParams {
		q.Set(k, v)
	}
	if o.PKCE {
		verifier, err := randomToken(32, "b64")
		if err != nil {
			return "", err
		}
		sum := sha256.Sum256([]byte(verifier))
		pending.verifier = verifier
		q.Set("code_challenge", base64.RawURLEncoding.EncodeToString(sum[:]))
		q.Set("code_challenge_method", "S256")
	}
	raw := resolveOAuthTemplate(o.AuthorizationURL, inst.Settings)
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Hostname() == "" {
		return "", fmt.Errorf("%w: authorization url is not valid", ErrInvalid)
	}
	merged := u.Query()
	for k, vs := range q {
		for _, v := range vs {
			merged.Add(k, v)
		}
	}
	u.RawQuery = merged.Encode()

	s.oauthMu.Lock()
	// Bound the pending map: drop expired entries, then refuse beyond a cap.
	now := time.Now()
	for k, p := range s.oauthPending {
		if now.After(p.expires) {
			delete(s.oauthPending, k)
		}
	}
	if len(s.oauthPending) >= 64 {
		s.oauthMu.Unlock()
		return "", fmt.Errorf("%w: too many consents in flight", ErrInvalid)
	}
	s.oauthPending[state] = pending
	s.oauthMu.Unlock()
	return u.String(), nil
}

// ExchangeOAuthCallback finishes a consent when the provider has redirected
// the browser back to this server: the state nonce identifies the pending
// consent (and with it the instance), the code is exchanged at the provider
// token endpoint and the refresh token is stored encrypted under the plugin's
// refresh-token setting. The access token primes the cache so the first plugin
// call needs no refresh round trip. The state is single-use and expires.
func (s *Store) ExchangeOAuthCallback(ctx context.Context, code, state string) error {
	if code == "" || state == "" {
		return fmt.Errorf("%w: the callback carries no code or state", ErrInvalid)
	}
	s.oauthMu.Lock()
	pending, ok := s.oauthPending[state]
	delete(s.oauthPending, state)
	s.oauthMu.Unlock()
	if !ok || time.Now().After(pending.expires) {
		return fmt.Errorf("%w: the consent state is unknown or expired; start the connection again", ErrOAuth)
	}
	return s.exchangeOAuthCode(ctx, pending, code)
}

// CancelOAuthConsent drops a pending consent without exchanging anything, for
// when the provider sent the browser back with an error instead of a code.
func (s *Store) CancelOAuthConsent(ctx context.Context, state string) {
	if state == "" {
		return
	}
	s.oauthMu.Lock()
	delete(s.oauthPending, state)
	s.oauthMu.Unlock()
}

// exchangeOAuthCode runs the token exchange of one pending consent: it posts
// the code to the provider token endpoint with the redirect URI and PKCE
// verifier the consent started with, then stores the refresh token.
func (s *Store) exchangeOAuthCode(ctx context.Context, pending oauthPending, code string) error {
	instanceID := pending.instanceID
	inst, plugin, err := s.oauthInstance(ctx, instanceID)
	if err != nil {
		return err
	}
	params := url.Values{}
	params.Set("grant_type", "authorization_code")
	params.Set("code", code)
	params.Set("redirect_uri", pending.redirectURI)
	params.Set("client_id", oauthSettingString(inst.Settings, plugin.Meta.OAuth.ClientIDSetting))
	if secret := s.oauthSecret(ctx, instanceID, plugin.Meta.OAuth.ClientSecretSetting); secret != "" {
		params.Set("client_secret", secret)
	}
	if pending.verifier != "" {
		params.Set("code_verifier", pending.verifier)
	}
	dests, err := s.approvedDestinations(inst, plugin)
	if err != nil {
		return err
	}
	resp, err := s.oauthTokenRequest(ctx, inst, plugin, params, dests)
	if err != nil {
		return err
	}
	refresh, _ := resp["refresh_token"].(string)
	if refresh == "" {
		return fmt.Errorf("%w: the provider returned no refresh token", ErrOAuth)
	}
	// Store the refresh token through a secret-only update, so validation,
	// encryption and redaction all apply without rewriting the instance's
	// other settings: an edit made while the exchange was in flight is never
	// reverted by this write.
	if err := s.storeOAuthRefreshToken(ctx, instanceID, plugin, refresh); err != nil {
		return fmt.Errorf("store oauth refresh token: %w", err)
	}
	s.cacheOAuthToken(instanceID, resp, sha256.Sum256([]byte(refresh)))
	return nil
}

// storeOAuthRefreshToken saves a refresh token from a completed code exchange
// under the instance's refresh-token setting. Unlike UpdateSettings it changes
// no other setting or secret, so a settings edit made while the exchange was
// in flight is never reverted; the complete settings set is still validated
// and the redactor limits still apply before the change commits. The instance
// must still be on the plugin the exchange ran for.
func (s *Store) storeOAuthRefreshToken(ctx context.Context, instanceID string, plugin Plugin, refresh string) error {
	release, err := s.acquireInstanceAuthorization(ctx, instanceID, true)
	if err != nil {
		return err
	}
	defer release()
	s.mu.Lock()
	defer s.mu.Unlock()
	inst, err := s.getInstanceLocked(ctx, instanceID)
	if err != nil {
		return err
	}
	if inst.PluginID != plugin.ID || inst.PluginVersion != plugin.Version {
		return fmt.Errorf("%w: the instance changed during the exchange; start the connection again", ErrConflict)
	}
	current, err := s.GetPlugin(ctx, inst.PluginID, inst.PluginVersion)
	if err != nil {
		return err
	}
	if current.Meta.OAuth == nil {
		return fmt.Errorf("%w: plugin does not use oauth", ErrInvalid)
	}
	name := current.Meta.OAuth.RefreshTokenSetting
	// Validate the complete set: the current plain settings and the current
	// secrets with the new refresh token substituted.
	merged := make(map[string]any, len(inst.Settings)+len(inst.ConfiguredSecrets)+1)
	for k, v := range inst.Settings {
		merged[k] = v
	}
	for _, secretName := range inst.ConfiguredSecrets {
		if secretName == name {
			continue
		}
		raw, err := s.secrets.Get(ctx, secretScope(instanceID), secretName)
		if err != nil {
			return fmt.Errorf("read existing secret: %w", err)
		}
		merged[secretName] = string(raw)
	}
	merged[name] = refresh
	if err := current.Meta.ValidateSettings(merged); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	if err := s.validateCandidateSecrets(ctx, instanceID, map[string]string{name: refresh}, nil); err != nil {
		return err
	}
	return s.commitWithRedactor(ctx, func(tx *sql.Tx, sec *secrets.Store) error {
		if sec == nil {
			return fmt.Errorf("%w: secrets store is required for secret settings", ErrInvalid)
		}
		if err := sec.Set(ctx, secretScope(instanceID), name, []byte(refresh)); err != nil {
			return fmt.Errorf("store oauth refresh token: %w", err)
		}
		return nil
	})
}

// ensureOAuthToken returns a valid access token for an instance, refreshing
// when the cached one is missing, near expiry, or derived from a different
// refresh token than the one currently stored. It runs without the store
// lock: the network call happens under a per-instance lock only, and the
// store-wide oauthMu is never held across it, so a slow provider endpoint
// stalls this instance's calls and never the whole store. It returns the
// token together with the hash of the refresh token it was derived from, so
// the caller can verify the account has not changed since.
func (s *Store) ensureOAuthToken(ctx context.Context, inst Instance, plugin Plugin, dests []pluginrt.ApprovedDestination) (string, [sha256.Size]byte, error) {
	o := plugin.Meta.OAuth
	refresh := s.oauthSecret(ctx, inst.ID, o.RefreshTokenSetting)
	if refresh == "" {
		return "", [sha256.Size]byte{}, fmt.Errorf("%w: the account is not connected", ErrOAuth)
	}
	hash := sha256.Sum256([]byte(refresh))
	// Fast path: a cached token that is still valid and was derived from the
	// currently stored refresh token needs no lock and no network call.
	s.oauthMu.Lock()
	if tok, ok := s.oauthTokens[inst.ID]; ok && time.Now().Before(tok.expiry) && tok.refreshHash == hash {
		s.oauthMu.Unlock()
		return tok.access, hash, nil
	}
	s.oauthMu.Unlock()

	// Slow path: one refresh per instance at a time.
	release := s.lockOAuthRefresh(inst.ID)
	defer release()
	// Re-read the refresh token and re-check the cache: the account may have
	// been reconnected, or another call may have refreshed, while we waited.
	refresh = s.oauthSecret(ctx, inst.ID, o.RefreshTokenSetting)
	if refresh == "" {
		return "", [sha256.Size]byte{}, fmt.Errorf("%w: the account is not connected", ErrOAuth)
	}
	hash = sha256.Sum256([]byte(refresh))
	s.oauthMu.Lock()
	if tok, ok := s.oauthTokens[inst.ID]; ok && time.Now().Before(tok.expiry) && tok.refreshHash == hash {
		s.oauthMu.Unlock()
		return tok.access, hash, nil
	}
	s.oauthMu.Unlock()

	params := url.Values{}
	params.Set("grant_type", "refresh_token")
	params.Set("refresh_token", refresh)
	params.Set("client_id", oauthSettingString(inst.Settings, o.ClientIDSetting))
	if secret := s.oauthSecret(ctx, inst.ID, o.ClientSecretSetting); secret != "" {
		params.Set("client_secret", secret)
	}
	resp, err := s.oauthTokenRequest(ctx, inst, plugin, params, dests)
	if err != nil {
		s.oauthMu.Lock()
		delete(s.oauthTokens, inst.ID)
		s.oauthMu.Unlock()
		return "", [sha256.Size]byte{}, err
	}
	access, _ := resp["access_token"].(string)
	if access == "" {
		s.oauthMu.Lock()
		delete(s.oauthTokens, inst.ID)
		s.oauthMu.Unlock()
		return "", [sha256.Size]byte{}, fmt.Errorf("%w: the provider returned no access token", ErrOAuth)
	}
	s.oauthMu.Lock()
	s.cacheOAuthTokenLocked(inst.ID, resp, hash)
	s.oauthMu.Unlock()
	return access, hash, nil
}

// oauthSecret reads one secret setting of an instance, empty when unset.
func (s *Store) oauthSecret(ctx context.Context, instanceID, name string) string {
	if name == "" || s.secrets == nil {
		return ""
	}
	raw, err := s.secrets.Get(ctx, secretScope(instanceID), name)
	if err != nil {
		return ""
	}
	return string(raw)
}

// cacheOAuthToken stores a fresh access token from a token response, tied to
// the hash of the refresh token it was derived from.
func (s *Store) cacheOAuthToken(instanceID string, resp map[string]any, refreshHash [sha256.Size]byte) {
	s.oauthMu.Lock()
	defer s.oauthMu.Unlock()
	s.cacheOAuthTokenLocked(instanceID, resp, refreshHash)
}

// cacheOAuthTokenLocked stores a token response; the caller holds oauthMu.
func (s *Store) cacheOAuthTokenLocked(instanceID string, resp map[string]any, refreshHash [sha256.Size]byte) {
	access, _ := resp["access_token"].(string)
	if access == "" {
		return
	}
	ttl := time.Hour
	if n, ok := resp["expires_in"].(float64); ok && n > 0 {
		ttl = time.Duration(n) * time.Second
	}
	expiry := time.Now().Add(ttl - oauthExpirySkew)
	if !expiry.After(time.Now()) {
		// The token lives shorter than the refresh skew; cache it only until
		// it actually expires, never longer.
		expiry = time.Now().Add(ttl)
	}
	// Bound the cache: one entry per instance, drop the oldest when full.
	if len(s.oauthTokens) >= 256 {
		var oldest string
		var oldestAt time.Time
		for id, tok := range s.oauthTokens {
			if oldest == "" || tok.expiry.Before(oldestAt) {
				oldest, oldestAt = id, tok.expiry
			}
		}
		delete(s.oauthTokens, oldest)
	}
	s.oauthTokens[instanceID] = oauthCachedToken{access: access, expiry: expiry, refreshHash: refreshHash}
}

// oauthTokenRequest POSTs a form to the provider token endpoint through an
// egress client built from the instance's approved destinations. The token
// URL must resolve to one of those destinations, so the user's permission
// approval covers the broker's calls exactly like the plugin's own.
func (s *Store) oauthTokenRequest(ctx context.Context, inst Instance, plugin Plugin, params url.Values, dests []pluginrt.ApprovedDestination) (map[string]any, error) {
	raw := resolveOAuthTemplate(plugin.Meta.OAuth.TokenURL, inst.Settings)
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Hostname() == "" {
		return nil, fmt.Errorf("%w: token url is not valid", ErrInvalid)
	}
	port := uint64(443)
	if strings.EqualFold(u.Scheme, "http") {
		port = 80
	}
	if p := u.Port(); p != "" {
		n, err := strconv.ParseUint(p, 10, 16)
		if err != nil {
			return nil, fmt.Errorf("%w: token url port is not valid", ErrInvalid)
		}
		port = n
	}
	allowed := false
	destinations := make([]httpegress.Destination, 0, len(dests))
	for _, d := range dests {
		// Each destination keeps its own flags; the client vets the token
		// request against the matched destination, not a client-wide union.
		destinations = append(destinations, httpegress.Destination{
			Hostname: d.Hostname, Port: d.Port,
			AllowPrivate: d.AllowPrivate, AllowInsecureHTTP: d.AllowInsecureHTTP,
		})
		if strings.EqualFold(d.Hostname, u.Hostname()) && uint64(d.Port) == port &&
			(d.Scheme == "" || strings.EqualFold(d.Scheme, u.Scheme)) {
			allowed = true
		}
	}
	if !allowed {
		return nil, fmt.Errorf("%w: the token endpoint is not an approved destination", ErrOAuth)
	}
	client, err := httpegress.NewWithOptions(destinations, httpegress.Options{
		RequestTimeout: oauthTokenTimeout,
	})
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrOAuth, err)
	}
	req := httpegress.Request{
		Method:  http.MethodPost,
		URL:     u.String(),
		Headers: http.Header{"Content-Type": []string{"application/x-www-form-urlencoded"}},
		Body:    []byte(params.Encode()),
	}
	res, err := client.Do(ctx, req)
	if err != nil {
		return nil, fmt.Errorf("%w: token request failed: %v", ErrOAuth, boundedOAuthDetail(err.Error()))
	}
	if res.StatusCode != 200 {
		return nil, fmt.Errorf("%w: the provider refused the token request (HTTP %d)", ErrOAuth, res.StatusCode)
	}
	var out map[string]any
	if err := json.Unmarshal(res.Body, &out); err != nil {
		return nil, fmt.Errorf("%w: the token reply is not valid JSON", ErrOAuth)
	}
	if errCode, _ := out["error"].(string); errCode != "" {
		return nil, fmt.Errorf("%w: the provider refused the token request: %s", ErrOAuth, boundedOAuthDetail(errCode))
	}
	return out, nil
}

// approvedDestinations resolves the instance's declared destinations the same
// way RuntimeConfig does, for broker calls made outside a plugin call.
func (s *Store) approvedDestinations(inst Instance, plugin Plugin) ([]pluginrt.ApprovedDestination, error) {
	out := make([]pluginrt.ApprovedDestination, 0, len(plugin.Meta.Permissions.Destinations))
	for _, d := range plugin.Meta.Permissions.Destinations {
		ad, err := resolveDestination(d, inst.Settings, inst.ApprovedHTTPInsecure, inst.ApprovedPrivateNet)
		if err != nil {
			return nil, err
		}
		out = append(out, ad)
	}
	return out, nil
}

// boundedOAuthDetail makes a short single-line detail safe for error text.
func boundedOAuthDetail(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 120 {
		s = s[:120] + "..."
	}
	return s
}
