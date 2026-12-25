// These tests verify that channel message listings apply the same secret
// redaction as the other settings pages that show stored text.
package web

import (
	"context"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"falco/internal/channel"
	"falco/internal/redact"
	"falco/internal/storage"
)

// TestChannelMessagesRedactDetail checks that a stored message detail that
// happens to contain a known secret is scrubbed before the listing serves it,
// the same way the timers listing scrubs its detail.
func TestChannelMessagesRedactDetail(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	db, err := storage.Open(ctx, filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	records := channel.NewStore(db)
	const secret = "unit-test-secret-value"
	if _, err := records.CreateMessage(ctx, channel.Message{
		PluginID: "p", InstanceID: "i", Direction: "out", Status: channel.MsgFailed,
		IdempotencyKey: "listed-message",
		Detail:         "provider said " + secret + " in its reply",
	}); err != nil {
		t.Fatal(err)
	}
	red, err := redact.New([]string{secret})
	if err != nil {
		t.Fatal(err)
	}
	client := channel.New(nil, nil, nil, records, channel.Options{})
	server := &Server{d: Deps{Channel: client, Redactor: func() *redact.Redactor { return red }}}
	request := httptest.NewRequest("GET", "/api/channel-messages", nil)
	response := httptest.NewRecorder()
	server.getChannelMessages(response, request)
	if response.Code != 200 {
		t.Fatalf("list=%d %s", response.Code, response.Body)
	}
	body := response.Body.String()
	if strings.Contains(body, secret) {
		t.Fatalf("known secret served unredacted: %s", body)
	}
	if !strings.Contains(body, "provider said") {
		t.Fatalf("message missing from listing: %s", body)
	}
}
