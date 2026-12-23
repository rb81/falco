// This file tests the channel API through the running app: a new contact is
// held for the user, approving releases the message, records survive
// uninstalling the plugin, and timers can be listed and cancelled.
package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"falco/internal/channel"
	"falco/internal/contacts"
	"falco/internal/inbox"
	"falco/internal/instructions"
	"falco/internal/nowctx"
	"falco/internal/orchestrator"
	"falco/internal/plugins"
	"falco/internal/timers"
)

// scheduleModel requests one scheduled send without invoking a real provider.
type scheduleModel struct {
	args  []byte
	calls int
}

// Next makes the request once and confirms its result is available to the chat.
func (m *scheduleModel) Next(_ context.Context, req orchestrator.ConversationRequest) (orchestrator.ConversationTurn, error) {
	m.calls++
	if m.calls == 1 {
		found := false
		for _, tool := range req.Tools {
			if tool.Name != "schedule_send" {
				continue
			}
			found = true
			var schema struct {
				Properties map[string]json.RawMessage `json:"properties"`
			}
			if err := json.Unmarshal(tool.InputSchema, &schema); err != nil {
				return orchestrator.ConversationTurn{}, err
			}
			adapter := channel.ScheduledSendSchema()["properties"].(map[string]any)
			for key, expected := range adapter {
				expectedJSON, _ := json.Marshal(expected)
				var actual, want any
				if err := json.Unmarshal(expectedJSON, &want); err != nil {
					return orchestrator.ConversationTurn{}, err
				}
				if err := json.Unmarshal(schema.Properties[key], &actual); err != nil || !reflect.DeepEqual(actual, want) {
					return orchestrator.ConversationTurn{}, fmt.Errorf("send schema mismatch for %s", key)
				}
			}
		}
		if !found {
			return orchestrator.ConversationTurn{}, fmt.Errorf("schedule_send unavailable")
		}
		return orchestrator.ConversationTurn{Call: &orchestrator.ConversationCall{Name: "schedule_send", Arguments: m.args}}, nil
	}
	if len(req.Messages) == 0 || !strings.Contains(req.Messages[len(req.Messages)-1].Content, `"status":"pending"`) {
		return orchestrator.ConversationTurn{}, fmt.Errorf("scheduled result missing")
	}
	return orchestrator.ConversationTurn{Answer: "Scheduled."}, nil
}

// TestScheduledSendUsesSavedZone checks the assembled app's model-to-adapter
// wiring, including persisted wall time and contact registration.
func TestScheduledSendUsesSavedZone(t *testing.T) {
	ctx := context.Background()
	a, err := New(ctx, Options{DataDir: t.TempDir(), Origin: "http://127.0.0.1:8484"})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	p, err := a.Plugins.InstallBuiltIn(ctx, `/*
---
id: scheduling-test
name: Scheduling test
version: 1.0.0
adapter: channel
purpose: Test scheduled sending.
identifiers: [email]
permissions:
  helpers: [log]
---
*/
throw new Error('not executed');`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Plugins.CreateInstance(ctx, plugins.CreateInstanceInput{ID: "test-account", PluginID: p.ID,
		PluginVersion: p.Version, Name: "Test", Enabled: true, Deletable: true, Access: "send", ApprovePermissions: true}); err != nil {
		t.Fatal(err)
	}
	if err := a.channel.Sync(ctx, "test-account"); err != nil {
		t.Fatal(err)
	}
	if err := instructions.New(a.DB).SetContext(ctx, nowctx.Settings{Timezone: "Asia/Tokyo"}); err != nil {
		t.Fatal(err)
	}
	loc, err := time.LoadLocation("Asia/Tokyo")
	if err != nil {
		t.Fatal(err)
	}
	target := time.Now().UTC().Truncate(time.Minute).Add(24 * time.Hour)
	local := target.In(loc).Format("2006-01-02T15:04")
	args := []byte(fmt.Sprintf(`{"account_id":"test-account","local_time":%q,"recipients":[{"identifier":"person@example.com"}],"body":"%s"}`,
		local, "Hello"))
	a.chat.inner = &scheduleModel{args: args}
	id, err := inbox.CreateConversation(ctx, a.DB)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := inbox.Send(ctx, a.DB, inbox.Conversation(id), "Schedule this message."); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Loop.Run(ctx, id); err != nil {
		t.Fatal(err)
	}
	list, err := a.timers.List(ctx, true, 10)
	if err != nil || len(list) != 1 || list[0].LocalTime != local || list[0].TimeZone != "Asia/Tokyo" ||
		list[0].RunAt != target.Format(time.RFC3339) {
		t.Fatalf("timer = %+v, %v", list, err)
	}
	detail, err := a.channel.Records().Contacts.FindDetail(ctx, "email", "person@example.com")
	if err != nil || detail.Status != contacts.Pending {
		t.Fatalf("contact = %+v, %v", detail, err)
	}
}

// TestScheduleReplacementAPI checks reviewed replacement and stale-writer rejection.
func TestScheduleReplacementAPI(t *testing.T) {
	s := startApp(t, t.TempDir())
	defer s.stop(t)
	c := s.c
	c.login(true)
	ctx := context.Background()
	c.must(http.StatusNoContent, "POST", "/api/plugins/smtp/install", nil)
	c.must(http.StatusCreated, "POST", "/api/channels", map[string]any{
		"id": "mail", "name": "Mail", "plugin_id": "smtp", "approve": true, "access": "send",
		"settings": map[string]any{"host": "mail.invalid", "port": 465, "security": "tls",
			"username": "me", "password": "example-password", "from_address": "me@example.com"},
	})
	old, err := s.app.timers.Create(ctx, timers.CreateInput{InstanceID: "mail", Operation: "send",
		Args:  []byte(`{"recipients":[{"identifier":"new@example.com","role":"to"}],"subject":"old","body":"old text"}`),
		Title: "Old", RunAt: time.Now().Add(time.Hour), CreatedBy: "agent"})
	if err != nil {
		t.Fatal(err)
	}
	path := "/api/timers/" + strconv.FormatInt(old.ID, 10)
	headers := map[string]string{"X-Falco-Request": "1", "Origin": c.origin, "Content-Type": "application/json"}
	if res, _ := c.raw("POST", path+"/replacement-preview", headers, "{}"); res.StatusCode != http.StatusForbidden {
		t.Fatalf("preview without CSRF: %d", res.StatusCode)
	}
	headers["X-Falco-CSRF"] = c.csrf
	headers["Origin"] = "https://other.invalid"
	if res, _ := c.raw("POST", path+"/replace", headers, "{}"); res.StatusCode != http.StatusForbidden {
		t.Fatalf("replacement with foreign origin: %d", res.StatusCode)
	}
	headers["Origin"] = c.origin
	for _, invalid := range []string{
		`{"account_id":"mail","account_id":"mail"}`,
		`{"message":{"body":"one","body":"two"}}`,
		`{"message":{"recipients":"[{\"identifier\":\"a\",\"identifier\":\"b\"}]"}}`,
		`{"unknown":true}`,
		`{} {}`,
	} {
		if res, _ := c.raw("POST", path+"/replacement-preview", headers, invalid); res.StatusCode != http.StatusBadRequest {
			t.Fatalf("invalid JSON accepted (%s): %d", invalid, res.StatusCode)
		}
	}
	if res, _ := c.raw("POST", path+"/replacement-preview", headers, `{"message":"`+strings.Repeat("x", 31<<10)+`"}`); res.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized preview: %d", res.StatusCode)
	}
	preview := map[string]any{
		"account_id": "mail", "title": "New", "local_time": time.Now().UTC().Add(2 * time.Hour).Format("2006-01-02T15:04"),
		"time_zone": "UTC", "fold": "",
		"message": map[string]any{"recipients": []map[string]string{{"identifier": "new@example.com", "role": "to"}},
			"subject": "new", "body": "new text"},
	}
	view := c.must(http.StatusOK, "GET", "/api/timers", nil)
	if !strings.Contains(view, `"scheduled_send"`) || !strings.Contains(view, `"contact_status":"pending"`) ||
		!strings.Contains(view, `"body":"old text"`) || strings.Contains(view, "example-password") {
		t.Fatalf("timer projection: %s", view)
	}
	// Historical details may contain arbitrary provider output, including secrets.
	if _, err := s.app.DB.ExecContext(ctx, `UPDATE timers SET status='failed', detail=? WHERE id=?`,
		"credential-looking-data "+strings.Repeat("x", 400), old.ID); err != nil {
		t.Fatal(err)
	}
	safe := c.must(http.StatusOK, "GET", "/api/timers", nil)
	if strings.Contains(safe, "credential-looking-data") || strings.Contains(safe, strings.Repeat("x", 300)) ||
		!strings.Contains(safe, `"detail":"unknown"`) || !strings.Contains(safe, "The send failed.") {
		t.Fatal("timer response exposed an unsafe historical detail or lacked fallback guidance")
	}
	_, err = s.app.DB.ExecContext(ctx, `INSERT INTO channel_messages
		(plugin_id,instance_id,direction,status,recipients_json,subject,body,attachments_json,thread_id,provider_ref,idempotency_key,detail,verdict,conversation_id,reply_to,auth,created_at,updated_at,timer_id,timer_run_at)
		VALUES ('smtp','mail','out','failed','[]','test','body','[]','','provider-private-text','test-outcome-key','credential-looking-data','','',0,'','now','now',?,?)`,
		old.ID, old.RunAt)
	if err != nil {
		t.Fatal(err)
	}
	for _, detached := range []bool{false, true} {
		if detached {
			if _, err := s.app.DB.ExecContext(ctx, `UPDATE channel_messages SET timer_id=NULL WHERE idempotency_key='test-outcome-key'`); err != nil {
				t.Fatal(err)
			}
		}
		log := c.must(http.StatusOK, "GET", "/api/channel-messages?status=failed", nil)
		if strings.Contains(log, "credential-looking-data") || strings.Contains(log, "provider-private-text") || !strings.Contains(log, `"status":"failed"`) {
			t.Fatal("scheduled message log exposed provider detail")
		}
	}
	if _, err := s.app.DB.ExecContext(ctx, `DELETE FROM channel_messages WHERE idempotency_key='test-outcome-key'`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.app.DB.ExecContext(ctx, `UPDATE timers SET status='pending', detail='' WHERE id=?`, old.ID); err != nil {
		t.Fatal(err)
	}
	c.must(http.StatusBadRequest, "POST", path+"/replace", preview)
	preview["confirmed"] = true
	c.must(http.StatusBadRequest, "POST", path+"/replace", preview)
	delete(preview, "confirmed")
	out := c.must(http.StatusOK, "POST", path+"/replacement-preview", preview)
	var reviewed struct {
		Message     json.RawMessage `json:"message"`
		ReviewToken string          `json:"review_token"`
	}
	if err := json.Unmarshal([]byte(out), &reviewed); err != nil || len(reviewed.Message) == 0 || reviewed.ReviewToken == "" {
		t.Fatalf("preview: %s %v", out, err)
	}
	preview["message"] = reviewed.Message
	preview["review_token"] = reviewed.ReviewToken
	preview["confirmed"] = true
	preview["title"] = "Changed after review"
	c.must(http.StatusBadRequest, "POST", path+"/replace", preview)
	preview["title"] = "New"
	c.must(http.StatusCreated, "POST", path+"/replace", preview)
	c.must(http.StatusConflict, "POST", path+"/replace", preview)
	pending, err := s.app.timers.List(ctx, true, 200)
	if err != nil || len(pending) != 1 || pending[0].ID == old.ID || !strings.Contains(string(pending[0].Args), "new text") {
		t.Fatalf("pending replacements: %+v %v", pending, err)
	}
	after, err := s.app.timers.Get(ctx, old.ID)
	if err != nil || after.Status != timers.StatusCancelled {
		t.Fatalf("original timer: %+v %v", after, err)
	}
	if _, err := s.app.DB.ExecContext(ctx, `UPDATE timers SET status='running' WHERE id=?`, pending[0].ID); err != nil {
		t.Fatal(err)
	}
	message := channel.Message{PluginID: "smtp", InstanceID: "mail", Direction: "out", Status: channel.MsgHeld,
		Recipients:     []channel.Recipient{{Identifier: "new@example.com", IdentifierType: "email", Role: "to"}},
		IdempotencyKey: "retained-message", TimerID: pending[0].ID, TimerRunAt: pending[0].RunAt}
	wrong := message
	wrong.InstanceID = "another-account"
	if _, err := s.app.channel.Records().CreateMessage(ctx, wrong); err == nil {
		t.Fatal("cross-account timer association accepted")
	}
	wrong = message
	wrong.TimerRunAt = old.RunAt
	if _, err := s.app.channel.Records().CreateMessage(ctx, wrong); err == nil {
		t.Fatal("wrong timer occurrence accepted")
	}
	messageID, err := s.app.channel.Records().CreateMessage(ctx, message)
	if err != nil {
		t.Fatal(err)
	}
	c.must(http.StatusNoContent, "DELETE", "/api/channels/mail", nil)
	retained, err := s.app.channel.Records().GetMessage(ctx, messageID)
	if err != nil || retained.TimerID != 0 || retained.Status != channel.MsgHeld {
		t.Fatalf("message history after account deletion: %+v %v", retained, err)
	}
}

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
	// Calendar settings belong to calendar accounts only.
	if strings.Contains(created, "invitations") {
		t.Fatalf("a mail account must not carry calendar settings: %s", created)
	}
	if list := c.must(http.StatusOK, "GET", "/api/channels", nil); strings.Contains(list, secret) || strings.Contains(list, "invitations") {
		t.Fatalf("list leaks the password or shows calendar settings: %s", list)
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
	if got := c.must(http.StatusOK, "GET", "/api/people?status=pending", nil); !strings.Contains(got, `"plugin_ids":["smtp"]`) {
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

	// The user builds the contact book: people with several details, a "me"
	// mark and a group. Bad input is refused.
	c.must(http.StatusBadRequest, "POST", "/api/people", map[string]any{"name": "X", "details": []map[string]any{{"identifier_type": "email", "identifier": "not-an-email"}}})
	c.must(http.StatusBadRequest, "POST", "/api/people", map[string]any{"name": ""})
	made := c.must(http.StatusCreated, "POST", "/api/people", map[string]any{"name": "Ann", "group": "work", "is_me": true,
		"details": []map[string]any{{"identifier_type": "email", "identifier": "Ann@Example.org", "label": "work"}, {"identifier_type": "email", "identifier": "ann@home.example", "label": "personal"}}})
	if !strings.Contains(made, `"status":"approved"`) || !strings.Contains(made, `"is_me":true`) || !strings.Contains(made, "ann@example.org") {
		t.Fatalf("new person: %s", made)
	}
	var ann struct {
		ID      int64 `json:"id"`
		Details []struct {
			ID int64 `json:"id"`
		} `json:"details"`
	}
	if err := json.Unmarshal([]byte(made), &ann); err != nil || len(ann.Details) != 2 {
		t.Fatalf("%v %s", err, made)
	}
	c.must(http.StatusConflict, "POST", "/api/people/"+strconv.FormatInt(ann.ID, 10)+"/details", map[string]any{"identifier_type": "email", "identifier": "ann@home.example"})
	if got := c.must(http.StatusOK, "GET", "/api/people?q=HOME&group=work", nil); !strings.Contains(got, `"name":"Ann"`) {
		t.Fatalf("search: %s", got)
	}
	detailPath := "/api/details/" + strconv.FormatInt(ann.Details[0].ID, 10)
	c.must(http.StatusBadRequest, "PUT", detailPath, map[string]any{"status": "weird"})
	if got := c.must(http.StatusOK, "PUT", detailPath, map[string]any{"status": "blocked", "is_approver": true, "label": "old"}); !strings.Contains(got, `"is_approver":false`) || !strings.Contains(got, `"label":"old"`) {
		t.Fatalf("blocked detail must not approve: %s", got)
	}
	c.must(http.StatusNoContent, "DELETE", detailPath, nil)
	c.must(http.StatusNotFound, "DELETE", detailPath, nil)

	// A change an agent asked for waits until the user approves it.
	ch, err := s.app.channel.Records().Contacts.Propose(ctx, contacts.ChangeInput{Action: contacts.ActionEdit, PersonID: ann.ID, Edits: contacts.Edits{Name: &[]string{"Anne"}[0]}})
	if err != nil {
		t.Fatal(err)
	}
	if got := c.must(http.StatusOK, "GET", "/api/status", nil); !strings.Contains(got, `"contact_changes":1`) {
		t.Fatalf("status: %s", got)
	}
	if got := c.must(http.StatusOK, "GET", "/api/contact-changes?status=pending", nil); !strings.Contains(got, `"summary"`) {
		t.Fatalf("changes: %s", got)
	}
	c.must(http.StatusNoContent, "POST", "/api/contact-changes/"+strconv.FormatInt(ch.ID, 10)+"/approve", nil)
	c.must(http.StatusNotFound, "POST", "/api/contact-changes/"+strconv.FormatInt(ch.ID, 10)+"/reject", nil)
	if got := c.must(http.StatusOK, "GET", "/api/people", nil); !strings.Contains(got, `"name":"Anne"`) {
		t.Fatalf("approved change: %s", got)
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
	if got := c.must(http.StatusOK, "GET", "/api/people", nil); !strings.Contains(got, "bob@example.org") || !strings.Contains(got, `"plugin_ids":["smtp"]`) {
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

// TestTimerReminderPreview checks that the timers API carries a reminder's
// text, redacted like any other shown text, and that plugin action timers
// never get a preview read from their arguments.
func TestTimerReminderPreview(t *testing.T) {
	s := startApp(t, t.TempDir())
	defer s.stop(t)
	c := s.c
	c.login(true)
	ctx := context.Background()
	c.must(http.StatusNoContent, "POST", "/api/plugins/smtp/install", nil)
	c.must(http.StatusCreated, "POST", "/api/channels", map[string]any{
		"id": "mail", "name": "Mail", "plugin_id": "smtp", "approve": true, "access": "send",
		"settings": map[string]any{"host": "mail.invalid", "port": 465, "security": "tls",
			"username": "me", "password": "example-password", "from_address": "me@example.com"},
	})
	conv, err := inbox.CreateConversation(ctx, s.app.DB)
	if err != nil {
		t.Fatal(err)
	}
	reminder, err := s.app.timers.Create(ctx, timers.CreateInput{ConversationID: conv,
		Text: "Bring the report example-password", Title: "Standup", RunAt: time.Now().Add(time.Hour), CreatedBy: "agent"})
	if err != nil {
		t.Fatal(err)
	}
	action, err := s.app.timers.Create(ctx, timers.CreateInput{InstanceID: "mail", Operation: "send",
		Args:  []byte(`{"recipients":[{"identifier":"new@example.com","role":"to"}],"subject":"s","body":"b"}`),
		Title: "Action", RunAt: time.Now().Add(time.Hour), CreatedBy: "agent"})
	if err != nil {
		t.Fatal(err)
	}
	previews := func() map[int64]string {
		var out struct {
			Timers []struct {
				ID       int64  `json:"id"`
				Reminder string `json:"reminder"`
			} `json:"timers"`
		}
		decode(t, c.must(http.StatusOK, "GET", "/api/timers", nil), &out)
		byID := map[int64]string{}
		for _, tm := range out.Timers {
			byID[tm.ID] = tm.Reminder
		}
		return byID
	}
	byID := previews()
	if got := byID[reminder.ID]; got != "Bring the report [REDACTED]" {
		t.Fatalf("reminder preview = %q", got)
	}
	if got := byID[action.ID]; got != "" {
		t.Fatalf("plugin action timer carried a reminder preview: %q", got)
	}
	if body := c.must(http.StatusOK, "GET", "/api/timers", nil); strings.Contains(body, "example-password") {
		t.Fatal("timer response exposed a secret")
	}
	// A reminder row whose arguments cannot be read shows no preview, not an error.
	if _, err := s.app.DB.ExecContext(ctx, `UPDATE timers SET args_json = 'not json' WHERE id = ?`, reminder.ID); err != nil {
		t.Fatal(err)
	}
	if got := previews()[reminder.ID]; got != "" {
		t.Fatalf("unreadable arguments produced a preview: %q", got)
	}
}
