// This file tests the channel API through the running app: a new contact is
// held for the user, approving releases the message, records survive
// uninstalling the plugin, and timers can be listed and cancelled.
package app

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"falco/internal/timers"
)

// TestChannelFlow installs the SMTP plugin, adds an account, sends to an
// unknown recipient, and walks the contact and message approval flow.
func TestChannelFlow(t *testing.T) {
	const secret = "s3cret-mail-pw"
	s := startApp(t, t.TempDir())
	defer s.stop(t)
	c := s.c
	c.login(true)
	ctx := context.Background()

	c.must(http.StatusNoContent, "POST", "/api/plugins/smtp/install", nil)
	body := map[string]any{"id": "mail", "name": "Mail", "plugin_id": "smtp", "approve": true, "access": "send",
		"settings": map[string]any{"host": "mail.invalid", "port": 465, "security": "tls", "username": "me",
			"password": secret, "from_address": "me@example.com"}}
	created := c.must(http.StatusCreated, "POST", "/api/channels", body)
	if strings.Contains(created, secret) || !strings.Contains(created, "list_contacts") || !strings.Contains(created, `"send"`) {
		t.Fatalf("unexpected account: %s", created)
	}
	if list := c.must(http.StatusOK, "GET", "/api/channels", nil); strings.Contains(list, secret) {
		t.Fatalf("list leaks the password: %s", list)
	}

	// Saved settings can be edited. The password stays when it is not sent, and
	// an emptied optional field is removed.
	c.must(http.StatusOK, "PUT", "/api/channels/mail", map[string]any{"settings": map[string]any{"port": 587, "security": "starttls", "from_name": "Me"}})
	c.must(http.StatusOK, "PUT", "/api/channels/mail", map[string]any{"settings": map[string]any{"from_name": ""}})
	if list := c.must(http.StatusOK, "GET", "/api/channels", nil); !strings.Contains(list, `"port":587`) || !strings.Contains(list, `"starttls"`) || strings.Contains(list, `"from_address":"me@example.com","host"`) == false || strings.Contains(list, `"from_name":"Me"`) || strings.Contains(list, secret) {
		t.Fatalf("edited settings: %s", list)
	}
	c.must(http.StatusOK, "PUT", "/api/channels/mail", map[string]any{"settings": map[string]any{"port": 465, "security": "tls"}})

	// The connection test needs a valid address and reports a failure plainly,
	// without the password, and remembers it for the status light.
	c.must(http.StatusBadRequest, "POST", "/api/channels/mail/test", map[string]any{"recipient": "nope"})
	code, text := c.do("POST", "/api/channels/mail/test", map[string]any{"recipient": "me@example.com"})
	if code != http.StatusBadGateway || strings.Contains(text, secret) {
		t.Fatalf("test of unreachable server: %d %s", code, text)
	}
	if list := c.must(http.StatusOK, "GET", "/api/channels", nil); !strings.Contains(list, `"state":"error"`) {
		t.Fatalf("the failure must be remembered: %s", list)
	}

	// An unknown recipient is held and becomes a pending contact.
	out, err := s.app.channel.Perform(ctx, "mail", "send",
		[]byte(`{"recipients":[{"identifier":"Bob@Example.org","role":"to"}],"subject":"Hi","body":"Hello"}`), "k1")
	if err != nil || !strings.Contains(out, "held") {
		t.Fatalf("send: %q %v", out, err)
	}
	held := c.must(http.StatusOK, "GET", "/api/channel-messages?status=held", nil)
	if !strings.Contains(held, "bob@example.org") {
		t.Fatalf("held list: %s", held)
	}
	if got := c.must(http.StatusOK, "GET", "/api/contacts?status=pending", nil); !strings.Contains(got, `"plugin_id":"smtp"`) {
		t.Fatalf("pending contacts: %s", got)
	}
	// Without approval the message cannot be released.
	c.must(http.StatusConflict, "POST", "/api/channel-messages/2/release", map[string]any{})
	// Approving the recipient releases it; the unreachable server fails it.
	c.must(http.StatusBadGateway, "POST", "/api/channel-messages/2/release", map[string]any{"approve_recipients": true})
	if log := c.must(http.StatusOK, "GET", "/api/channel-messages?status=failed", nil); !strings.Contains(log, "bob@example.org") {
		t.Fatalf("message log: %s", log)
	}
	c.must(http.StatusConflict, "POST", "/api/channel-messages/2/discard", nil)

	// The user adds and blocks contacts; bad input is refused.
	c.must(http.StatusBadRequest, "POST", "/api/contacts", map[string]any{"instance_id": "mail", "identifier": "not-an-email"})
	c.must(http.StatusBadRequest, "POST", "/api/contacts", map[string]any{"instance_id": "nope", "identifier": "a@example.org"})
	made := c.must(http.StatusCreated, "POST", "/api/contacts", map[string]any{"instance_id": "mail", "identifier": "Ann@Example.org", "name": "Ann", "is_approver": true})
	if !strings.Contains(made, `"status":"approved"`) || !strings.Contains(made, `"is_approver":true`) {
		t.Fatalf("new contact: %s", made)
	}
	var ann struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal([]byte(made), &ann); err != nil {
		t.Fatal(err)
	}
	annPath := "/api/contacts/" + strconv.FormatInt(ann.ID, 10)
	c.must(http.StatusBadRequest, "PUT", annPath, map[string]any{"status": "weird"})
	if got := c.must(http.StatusOK, "PUT", annPath, map[string]any{"status": "blocked", "is_approver": true}); !strings.Contains(got, `"is_approver":false`) {
		t.Fatalf("blocked contact must not approve: %s", got)
	}

	// Timers can be listed and cancelled.
	tm, err := s.app.timers.Create(ctx, timers.CreateInput{ConversationID: "c1", Title: "t", Text: "x", RunAt: time.Now().Add(time.Hour), CreatedBy: "user"})
	if err != nil {
		t.Fatal(err)
	}
	if got := c.must(http.StatusOK, "GET", "/api/timers?pending=1", nil); !strings.Contains(got, `"title":"t"`) {
		t.Fatalf("timers: %s", got)
	}
	c.must(http.StatusNoContent, "DELETE", "/api/timers/"+strconv.FormatInt(tm.ID, 10), nil)
	c.must(http.StatusConflict, "DELETE", "/api/timers/"+strconv.FormatInt(tm.ID, 10), nil)

	// Uninstalling removes the plugin but keeps contacts and messages.
	c.must(http.StatusNoContent, "DELETE", "/api/channels/mail", nil)
	c.must(http.StatusNoContent, "DELETE", "/api/plugins/smtp", nil)
	c.must(http.StatusNotFound, "POST", "/api/channels", body)
	if got := c.must(http.StatusOK, "GET", "/api/contacts", nil); !strings.Contains(got, "bob@example.org") || !strings.Contains(got, `"plugin_id":"smtp"`) {
		t.Fatalf("contacts lost after uninstall: %s", got)
	}
	if got := c.must(http.StatusOK, "GET", "/api/channel-messages", nil); !strings.Contains(got, "bob@example.org") {
		t.Fatalf("messages lost after uninstall: %s", got)
	}
}

// TestReceiveOnlyAccount installs the IMAP plugin and checks that its account
// is shown as receive only, that testing it needs no recipient (and fails
// plainly when the server is unreachable), and that the guardian model role
// exists but is empty until the user chooses one.
func TestReceiveOnlyAccount(t *testing.T) {
	const secret = "s3cret-imap-pw"
	s := startApp(t, t.TempDir())
	defer s.stop(t)
	c := s.c
	c.login(true)

	c.must(http.StatusNoContent, "POST", "/api/plugins/imap/install", nil)
	c.must(http.StatusCreated, "POST", "/api/channels", map[string]any{"id": "inbox", "name": "Inbox", "plugin_id": "imap", "approve": true, "access": "read",
		"settings": map[string]any{"host": "mail.invalid", "port": 993, "security": "tls", "username": "me",
			"password": secret, "mailbox": "INBOX", "quarantine_level": "all"}})
	list := c.must(http.StatusOK, "GET", "/api/channels", nil)
	if !strings.Contains(list, `"receive_only":true`) || strings.Contains(list, secret) || strings.Contains(list, `"tools":["get_message","list_contacts","list_messages","send"`) {
		t.Fatalf("channel list: %s", list)
	}
	code, text := c.do("POST", "/api/channels/inbox/test", nil) // no body, as the UI sends
	if code != http.StatusBadGateway || strings.Contains(text, secret) {
		t.Fatalf("test of unreachable server: %d %s", code, text)
	}
	if models := c.must(http.StatusOK, "GET", "/api/models", nil); !strings.Contains(models, `"guardian":null`) {
		t.Fatalf("the guardian role must be listed and empty: %s", models)
	}
	if q := c.must(http.StatusOK, "GET", "/api/channel-messages?status=quarantined", nil); !strings.Contains(q, `"messages":[]`) {
		t.Fatalf("quarantine list: %s", q)
	}
}
