// Tests for the oauth block of plugin metadata.
package pluginmeta

import (
	"strings"
	"testing"
)

// oauthBase is a minimal valid plugin that declares an oauth block.
const oauthBase = `id: oauth-test
name: OAuth Test
version: 1.0.0
adapter: calendar
purpose: Test the oauth block.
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
  - name: accounts_url
    label: Accounts URL
    type: url
    required: true
  - name: api_base
    label: API Base
    type: url
    required: true
`

func TestOAuthBlockValid(t *testing.T) {
	m, err := Parse(strings.NewReader(plugin(oauthBase)))
	if err != nil {
		t.Fatalf("valid oauth block refused: %v", err)
	}
	if m.OAuth == nil || m.OAuth.RefreshTokenSetting != "refresh_token" || m.OAuth.ClientIDSetting != "client_id" {
		t.Fatalf("oauth block: %+v", m.OAuth)
	}
	if m.OAuth.RedirectURI != "http://localhost" || m.OAuth.ExtraAuthParams["access_type"] != "offline" {
		t.Fatalf("oauth fields: %+v", m.OAuth)
	}
}

func TestOAuthBlockInvalid(t *testing.T) {
	for name, mutate := range map[string]func(string) string{
		"missing token url": func(s string) string {
			return strings.Replace(s, "  token_url: \"{accounts_url}/oauth/v2/token\"\n", "", 1)
		},
		"bad redirect host": func(s string) string {
			return strings.Replace(s, `redirect_uri: "http://localhost"`, `redirect_uri: "http://example.com/cb"`, 1)
		},
		"https redirect ok but ftp no": func(s string) string {
			return strings.Replace(s, `redirect_uri: "http://localhost"`, `redirect_uri: "ftp://localhost"`, 1)
		},
		"client id not string": func(s string) string {
			return strings.Replace(s, "client_id_setting: client_id", "client_id_setting: api_base", 1)
		},
		"refresh not secret": func(s string) string {
			return strings.Replace(s, "refresh_token_setting: refresh_token", "refresh_token_setting: client_id", 1)
		},
		"refresh in raw secrets": func(s string) string {
			return strings.Replace(s, "raw_secrets: []", "raw_secrets: [refresh_token]", 1)
		},
		"refresh without binding": func(s string) string {
			return strings.Replace(s, `    - setting: refresh_token
      destination:
        from_setting: api_base
      header: authorization
`, "", 1)
		},
		"placeholder unknown": func(s string) string {
			return strings.Replace(s, "{accounts_url}/oauth/v2/auth", "{nope}/oauth/v2/auth", 1)
		},
		"placeholder secret": func(s string) string {
			return strings.Replace(s, "{accounts_url}/oauth/v2/auth", "{client_secret}/oauth/v2/auth", 1)
		},
		"client secret in raw": func(s string) string {
			return strings.Replace(s, "raw_secrets: []", "raw_secrets: [client_secret]", 1)
		},
	} {
		if _, err := Parse(strings.NewReader(plugin(mutate(oauthBase)))); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestOAuthBlockFilesRefused(t *testing.T) {
	// Files plugins cannot do network calls, so they cannot declare oauth.
	files := strings.Replace(oauthBase, "adapter: calendar", "adapter: files", 1)
	files = strings.Replace(files, "id: oauth-test", "id: oauth-files", 1)
	if _, err := Parse(strings.NewReader(plugin(files))); err == nil {
		t.Error("files plugin with oauth accepted")
	}
}

func TestOAuthRedirectLoopbackVariants(t *testing.T) {
	for _, uri := range []string{"http://localhost", "http://127.0.0.1:8080/cb", "http://[::1]/cb", "https://app.example.com/cb"} {
		s := strings.Replace(oauthBase, `redirect_uri: "http://localhost"`, `redirect_uri: "`+uri+`"`, 1)
		if _, err := Parse(strings.NewReader(plugin(s))); err != nil {
			t.Errorf("redirect %q refused: %v", uri, err)
		}
	}
}
