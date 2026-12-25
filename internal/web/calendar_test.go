// These tests verify that calendar invitation listings and settings apply the
// same secret redaction as the other settings pages that show stored text.
package web

import (
	"context"
	"database/sql"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"falco/internal/calendar"
	"falco/internal/redact"
	"falco/internal/storage"
)

// setupCalendarTestDB opens a database with a minimal plugin and instance so
// calendar_actions and calendar_settings rows can reference them.
func setupCalendarTestDB(t *testing.T) *sql.DB {
	t.Helper()
	ctx := context.Background()
	db, err := storage.Open(ctx, filepath.Join(t.TempDir(), "f.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	digest := strings.Repeat("d", 32)
	if _, err := db.Exec(`INSERT INTO plugins(id, version, adapter, digest, source, metadata_json, built_in, created_at)
		VALUES ('caldav', '1.0.0', 'calendar', CAST(? AS BLOB), 'src', '{}', 1, 'now')`, digest); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO plugin_instances(id, plugin_id, plugin_version, name, enabled, deletable, settings_json,
		approved_digest, created_at, updated_at) VALUES ('cal', 'caldav', '1.0.0', 'Cal', 1, 0, '{}', CAST(? AS BLOB), 'now', 'now')`, digest); err != nil {
		t.Fatal(err)
	}
	return db
}

// TestRedactCalendarAction checks that the helper scrubs known secrets from
// the detail, args and summary fields of a calendar action.
func TestRedactCalendarAction(t *testing.T) {
	const secret = "unit-test-secret-value"
	red, err := redact.New([]string{secret})
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{d: Deps{Redactor: func() *redact.Redactor { return red }}}
	a := calendar.Action{
		Detail:  "server said " + secret + " in its reply",
		Args:    `{"title":"provider echoed ` + secret + `"}`,
		Summary: "Create event: " + secret,
	}
	redactCalendarAction(s, &a)
	if strings.Contains(a.Detail, secret) {
		t.Fatalf("detail not redacted: %s", a.Detail)
	}
	if strings.Contains(a.Args, secret) {
		t.Fatalf("args not redacted: %s", a.Args)
	}
	if strings.Contains(a.Summary, secret) {
		t.Fatalf("summary not redacted: %s", a.Summary)
	}
}

// TestCalendarSettingsRedactRefreshError checks that a calendar's refresh
// error and organizer address are scrubbed before the calendars listing
// serves them, and that action fields in the same view are scrubbed too.
func TestCalendarSettingsRedactRefreshError(t *testing.T) {
	ctx := context.Background()
	db := setupCalendarTestDB(t)
	const secret = "unit-test-secret-value"

	_, err := db.ExecContext(ctx, `INSERT INTO calendar_settings
		(instance_id, invite_enabled, mail_instance_id, refresh_seconds, server_sends, server_sends_mode, organizer, refreshed_at, refresh_error)
		VALUES ('cal', 1, '', 300, -1, 'auto', ?, '', ?)`,
		"organizer-"+secret+"@example.com", "refresh failed: "+secret)
	if err != nil {
		t.Fatal(err)
	}
	now := "2026-12-25T12:00:00Z"
	later := "2027-01-25T12:00:00Z"
	_, err = db.ExecContext(ctx, `INSERT INTO calendar_actions
		(instance_id, tool, args_json, event_key, attendees_json, state, detail, created_at, updated_at, expires_at)
		VALUES ('cal', 'create_event', ?, 'evt-1', '[]', 'held', ?, ?, ?, ?)`,
		`{"title":"provider echoed `+secret+`"}`,
		"server said "+secret+" in its reply",
		now, now, later)
	if err != nil {
		t.Fatal(err)
	}

	red, err := redact.New([]string{secret})
	if err != nil {
		t.Fatal(err)
	}
	cal := calendar.New(nil, nil, nil, calendar.Options{DB: db})
	s := &Server{d: Deps{Calendar: cal, Redactor: func() *redact.Redactor { return red }}}

	v := s.invitationsOf(httptest.NewRequest("GET", "/", nil), "cal")
	if v == nil {
		t.Fatal("invitationsOf returned nil")
	}
	if strings.Contains(v.Settings.RefreshError, secret) {
		t.Fatalf("refresh error served unredacted: %s", v.Settings.RefreshError)
	}
	if strings.Contains(v.Settings.Organizer, secret) {
		t.Fatalf("organizer served unredacted: %s", v.Settings.Organizer)
	}
	if len(v.Actions) == 0 {
		t.Fatal("expected at least one action in the view")
	}
	for _, a := range v.Actions {
		if strings.Contains(a.Detail, secret) || strings.Contains(a.Args, secret) || strings.Contains(a.Summary, secret) {
			t.Fatalf("action field served unredacted: %+v", a)
		}
	}
}
