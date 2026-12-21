// This file tests the calendar account API through the running app: access
// levels decide the tools, the password stays write-only, and a rejected
// login is reported without leaking the password.
package app

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestCalendarAccounts creates a calendar account, changes its access level,
// tests the connection against a server that refuses the login, and deletes it.
func TestCalendarAccounts(t *testing.T) {
	const secret = "s3cret-calendar-pw"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()
	s := startApp(t, t.TempDir())
	defer s.stop(t)
	c := s.c
	c.login(true)

	// Calendar plugins are optional: none is installed until the user picks one.
	c.must(http.StatusNotFound, "POST", "/api/calendars", map[string]any{"id": "x", "name": "X", "approve": true})
	c.must(http.StatusNoContent, "POST", "/api/plugins/caldav/install", nil)

	body := map[string]any{"id": "work", "name": "Work", "plugin_id": "caldav", "approve": true,
		"settings": map[string]any{"url": srv.URL + "/dav/", "username": "me@example.com", "password": secret}}
	c.must(http.StatusBadRequest, "POST", "/api/calendars", body) // plain http and loopback need acceptance
	body["allow_insecure_http"], body["allow_private_network"] = true, true
	body["access"] = "nonsense"
	c.must(http.StatusBadRequest, "POST", "/api/calendars", body)
	delete(body, "access")

	// The default level is read only: list tools, no write or delete tools.
	created := c.must(http.StatusCreated, "POST", "/api/calendars", body)
	if strings.Contains(created, secret) || !strings.Contains(created, `"access":"read"`) ||
		!strings.Contains(created, "list_events") || strings.Contains(created, "create_event") {
		t.Fatalf("unexpected read-only account: %s", created)
	}
	// The display name can be changed; blank is refused.
	if got := c.must(http.StatusOK, "PUT", "/api/calendars/work", map[string]any{"name": "Office"}); !strings.Contains(got, `"name":"Office"`) {
		t.Fatalf("rename not applied: %s", got)
	}
	c.must(http.StatusBadRequest, "PUT", "/api/calendars/work", map[string]any{"name": "a\x00b"})
	// Full access adds the write and delete tools at once.
	updated := c.must(http.StatusOK, "PUT", "/api/calendars/work", map[string]any{"access": "full"})
	if !strings.Contains(updated, "delete_event") || !strings.Contains(updated, "create_event") {
		t.Fatalf("full access lacks tools: %s", updated)
	}
	// Lowering the level removes them again.
	lowered := c.must(http.StatusOK, "PUT", "/api/calendars/work", map[string]any{"access": "read_write"})
	if strings.Contains(lowered, "delete_event") || !strings.Contains(lowered, "update_event") {
		t.Fatalf("read_write has wrong tools: %s", lowered)
	}
	// Invitation settings: on by default, with no warning until the server is found not to send
	// is chosen; bad values and unknown accounts are refused.
	if !strings.Contains(lowered, `"invite_enabled":true`) || strings.Contains(lowered, `"warning"`) {
		t.Fatalf("invitation defaults missing: %s", lowered)
	}
	off := c.must(http.StatusOK, "PUT", "/api/calendars/work", map[string]any{"invite_enabled": false, "refresh_seconds": 900})
	if !strings.Contains(off, `"invite_enabled":false`) || !strings.Contains(off, `"refresh_seconds":900`) {
		t.Fatalf("invitation settings not saved: %s", off)
	}
	c.must(http.StatusBadRequest, "PUT", "/api/calendars/work", map[string]any{"refresh_seconds": 5})
	c.must(http.StatusBadRequest, "PUT", "/api/calendars/work", map[string]any{"mail_instance_id": "nope"})
	c.must(http.StatusNotFound, "DELETE", "/api/calendars/work/actions/999", nil)
	list := c.must(http.StatusOK, "GET", "/api/calendars", nil)
	if strings.Contains(list, secret) || !strings.Contains(list, `"access_levels"`) {
		t.Fatalf("list leaks the password or lacks levels: %s", list)
	}
	// A refused login is reported plainly, without the password.
	code, text := c.do("POST", "/api/calendars/work/test", nil)
	if code != http.StatusBadGateway || strings.Contains(text, secret) || !strings.Contains(text, "rejected") {
		t.Fatalf("test of refused login: %d %s", code, text)
	}
	if after := c.must(http.StatusOK, "GET", "/api/calendars", nil); !strings.Contains(after, `"state":"error"`) || !strings.Contains(after, `"checked_at"`) {
		t.Fatalf("the check result must be remembered with its time: %s", after)
	}
	c.must(http.StatusNoContent, "DELETE", "/api/calendars/work", nil)
	c.must(http.StatusNotFound, "PUT", "/api/calendars/work", map[string]any{"access": "read"})

	// Uninstalling removes the plugin everywhere; protected plugins refuse.
	c.must(http.StatusNoContent, "DELETE", "/api/plugins/caldav", nil)
	c.must(http.StatusNotFound, "POST", "/api/calendars", map[string]any{"id": "y", "name": "Y", "approve": true})
	c.must(http.StatusConflict, "DELETE", "/api/plugins/openai-compatible", nil)
	if list := c.must(http.StatusOK, "GET", "/api/plugins", nil); strings.Contains(list, `"installed":true,"id":"caldav"`) {
		t.Fatalf("caldav still installed: %s", list)
	}
}

// TestProviderPresetsComeFromPlugin checks the web page learns provider
// presets from the plugin's own metadata, not from built-in lists.
func TestProviderPresetsComeFromPlugin(t *testing.T) {
	s := startApp(t, t.TempDir())
	defer s.stop(t)
	s.c.login(true)
	got := s.c.must(http.StatusOK, "GET", "/api/models", nil)
	if !strings.Contains(got, `"presets":[{"id":"openrouter"`) || strings.Contains(got, "provider_form") {
		t.Fatalf("presets missing from plugin view: %s", got)
	}
}
