// These tests check receiving: the fetch loop and cursor, the guardian
// verdict deciding quarantine, the user-set threshold, blocked and repeated
// messages, that agents can never read quarantined mail, and release/discard.
package channel

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"falco/internal/approvals"
	"falco/internal/contacts"
	"falco/internal/content"
	"falco/internal/guardian"
	"falco/internal/pluginrt"
)

const inboundPlugin = `/*
---
id: testmail
name: Test mail
version: 1.0.0
adapter: channel
purpose: Test channel.
identifiers: [email]
permissions:
  helpers: [log]
settings:
  - { name: level, label: Level, type: enum, options: [all, undetermined, malicious], default: undetermined }
inbound:
  scale: [malicious, undetermined, benign]
  checks: [Phishing]
  quarantine_at: undetermined
  threshold_setting: level
  watch: true
---
*/
throw new Error('not executed');`

// fakeJudge gives each message the verdict named in its body.
type fakeJudge struct {
	mu       sync.Mutex
	policies []guardian.Policy
}

// Judge returns a verdict from the first word of the material's body.
func (j *fakeJudge) Judge(_ context.Context, material string, p guardian.Policy) guardian.Verdict {
	j.mu.Lock()
	j.policies = append(j.policies, p)
	j.mu.Unlock()
	level := "benign"
	for _, v := range p.Scale {
		if strings.Contains(material, "verdict:"+v) {
			level = v
		}
	}
	v := guardian.Verdict{Level: level, Reasons: []string{"test"}}
	v.Quarantine = p.Threshold == guardian.All
	for i, s := range p.Scale {
		if s == level && p.Threshold != guardian.All {
			for j, t := range p.Scale {
				if t == p.Threshold && i <= j {
					v.Quarantine = true
				}
			}
		}
	}
	return v
}

// inboxFixture builds a fixture whose engine serves the given fetch batches.
type inboxFixture struct {
	*fixture
	judge   *fakeJudge
	batches []string
	notes   []string
	noteIDs []int64
	cursors []string
}

// newInboxFixture sets up an inbound channel; each fetch call pops one batch.
func newInboxFixture(t *testing.T, batches ...string) *inboxFixture {
	t.Helper()
	jf := &inboxFixture{judge: &fakeJudge{}, batches: batches}
	opts := Options{Judge: jf.judge, Notify: func(_ context.Context, _, text string, messageID int64) error {
		jf.notes = append(jf.notes, text)
		jf.noteIDs = append(jf.noteIDs, messageID)
		return nil
	}}
	jf.fixture = newFixtureWith(t, "read", inboundPlugin, opts)
	jf.eng.reply = func(c pluginrt.Call) (json.RawMessage, error) {
		switch c.Operation {
		case "fetch":
			jf.cursors = append(jf.cursors, c.Request.(map[string]any)["cursor"].(string))
			if len(jf.batches) == 0 {
				return json.RawMessage(`{"cursor":"end","messages":[],"more":false}`), nil
			}
			b := jf.batches[0]
			jf.batches = jf.batches[1:]
			return json.RawMessage(b), nil
		case "watch":
			return json.RawMessage(`{"changed":true}`), nil
		}
		return nil, errors.New("unexpected " + c.Operation)
	}
	return jf
}

func msg(id, from, body string) string {
	return `{"id":"` + id + `","from":{"name":"Eve","identifier":"` + from + `"},"subject":"Sub ` + id + `","body":"` + body + `"}`
}

// TestInboundTriggerTransaction checks that a failed trigger leaves fresh
// mail retryable or a release still in Review, and that waking sees committed data.
func TestInboundTriggerTransaction(t *testing.T) {
	for _, mode := range []string{"fresh", "release"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			batch := `{"cursor":"mail-cursor","messages":[` + msg("1", "eve@example.com", "private body") + `]}`
			f := newInboxFixture(t, batch, batch, batch)
			s := f.client.store
			if _, err := s.db.Exec(`CREATE TABLE test_inbound_events (message_id INTEGER PRIMARY KEY)`); err != nil {
				t.Fatal(err)
			}
			fail := errors.New("trigger failed")
			triggerErr := fail
			var id int64
			var calls, wakes int
			f.client.opts.NotifyTx = func(ctx context.Context, tx *sql.Tx, title, text string, messageID int64) (string, error) {
				calls++
				id = messageID
				m, err := s.GetMessageTx(ctx, tx, id)
				if err != nil || m.Status != MsgReceived || title != "Message from eve@example.com" ||
					!strings.Contains(text, fmt.Sprintf("ref:message/%d", id)) ||
					strings.Contains(text, m.Subject) || strings.Contains(text, m.Body) {
					t.Fatalf("trigger saw %v (%v), title %q and notice %q", m, err, title, text)
				}
				if _, err := tx.ExecContext(ctx, `INSERT INTO test_inbound_events VALUES (?)`, id); err != nil {
					return "", err
				}
				if _, err := tx.ExecContext(ctx, `UPDATE channel_messages SET conversation_id = 'back-office' WHERE id = ?`, id); err != nil {
					return "", err
				}
				return "back-office", triggerErr
			}
			f.client.opts.Wake = func(chat string) {
				wakes++
				m, err := s.GetMessage(ctx, id)
				if err != nil || chat != "back-office" || m.ConversationID != chat || !indexed(t, s, id) {
					t.Errorf("wake saw %v (%v) for chat %q before acceptance committed", m, err, chat)
				}
			}
			poll := func() error {
				_, err := f.client.Poll(ctx, "mail")
				return err
			}
			accept := poll
			var retryErr error
			if mode == "release" {
				if err := poll(); err != nil || calls != 0 {
					t.Fatalf("quarantine triggered notification (%d) or poll failed: %v", calls, err)
				}
				rows, err := s.ListMessages(ctx, "", MsgQuarantined, "", 10)
				if err != nil || len(rows) != 1 {
					t.Fatalf("quarantine = %v (%v)", rows, err)
				}
				heldID := rows[0].ID
				accept = func() error { return f.client.Release(ctx, heldID) }
				retryErr = ErrNotReleasable
			} else {
				f.approve(t, "eve@example.com")
			}
			if err := accept(); !errors.Is(err, fail) {
				t.Fatalf("failed acceptance = %v, want trigger error", err)
			}
			m, err := s.GetMessage(ctx, id)
			if mode == "fresh" {
				cursor, cursorErr := s.Cursor(ctx, "mail")
				if err != ErrNotFound || cursorErr != nil || cursor != "" {
					t.Fatalf("failed fresh acceptance left a message (%v) or advanced cursor to %q (%v)", err, cursor, cursorErr)
				}
			} else if err != nil || m.Status != MsgQuarantined || m.ConversationID != "" {
				t.Fatalf("failed release = %v (%v), want unlinked quarantine", m, err)
			}
			count := func(query string, want int) {
				t.Helper()
				var got int
				if err := s.db.QueryRow(query).Scan(&got); err != nil || got != want {
					t.Fatalf("%s = %d (%v), want %d", query, got, err, want)
				}
			}
			const events = `SELECT count(*) FROM test_inbound_events`
			const receipts = `SELECT count(*) FROM approval_receipts`
			count(events, 0)
			count(receipts, 0)
			if wakes != 0 || indexed(t, s, id) {
				t.Fatal("rolled-back trigger woke the agent or indexed the message")
			}
			triggerErr = nil
			if err := accept(); err != nil {
				t.Fatalf("retry acceptance: %v", err)
			}
			if err := accept(); !errors.Is(err, retryErr) || calls != 2 || wakes != 1 || len(f.notes) != 0 {
				t.Fatalf("repeat = %v; triggers %d, wakes %d, legacy notifications %v", err, calls, wakes, f.notes)
			}
			count(events, 1)
			if mode == "release" {
				count(receipts, 1)
			}
		})
	}
}

// TestInboundFlow covers fetching, verdicts, quarantine, reading and release.
func TestInboundFlow(t *testing.T) {
	ctx := context.Background()
	f := newInboxFixture(t,
		`{"cursor":"c1","more":true,"messages":[`+msg("1", "Eve@Example.com", "hello")+`,`+msg("2", "bad@example.com", "verdict:malicious")+`]}`,
		`{"cursor":"c2","more":false,"messages":[`+msg("3", "x@example.com", "verdict:undetermined")+`,`+msg("1", "eve@example.com", "again")+`]}`)
	f.approve(t, "eve@example.com")
	n, err := f.client.Poll(ctx, "mail")
	if err != nil || n != 3 {
		t.Fatalf("poll: %d, %v", n, err)
	}
	if got := strings.Join(f.cursors, ","); got != ",c1" {
		t.Fatalf("cursors used: %q", got)
	}
	if c, _ := f.client.store.Cursor(ctx, "mail"); c != "c2" {
		t.Fatalf("cursor %q", c)
	}
	if len(f.notes) != 1 || strings.Contains(f.notes[0], "Sub") || !strings.Contains(f.notes[0], "eve@example.com") ||
		!strings.Contains(f.notes[0], "](ref:message/") {
		t.Fatalf("notes: %q", f.notes)
	}
	// The notice carries the stored message id, so the app can link the chat
	// it opens back to the message.
	if len(f.noteIDs) != 1 || f.noteIDs[0] <= 0 {
		t.Fatalf("note message ids: %v", f.noteIDs)
	}
	if m, err := f.client.store.GetMessage(ctx, f.noteIDs[0]); err != nil || m.Status != MsgReceived {
		t.Fatalf("noted message: %+v %v", m, err)
	}
	msgs, _ := f.client.store.ListMessages(ctx, "", "", "", 10)
	status := map[string]string{}
	for _, m := range msgs {
		status[m.Subject] = m.Status
	}
	if status["Sub 1"] != MsgReceived || status["Sub 2"] != MsgQuarantined || status["Sub 3"] != MsgQuarantined {
		t.Fatalf("statuses: %v", status)
	}
	if ct, _ := f.client.store.Contacts.ListDetails(ctx, "testmail", StatusPending, 10); len(ct) != 2 {
		t.Fatalf("unknown senders become pending contacts: %d", len(ct))
	}

	// The agent sees only received mail.
	out, err := f.exec(t, OpListMessages, `{}`)
	if err != nil || !strings.Contains(out, "Sub 1") || strings.Contains(out, "Sub 2") || strings.Contains(out, "Sub 3") {
		t.Fatalf("list: %v %s", err, out)
	}
	if out, err = f.exec(t, OpGetMessage, `{"id":1}`); err != nil || !strings.Contains(out, "untrusted") || !strings.Contains(out, "hello") {
		t.Fatalf("get: %v %s", err, out)
	}
	for _, id := range []string{"2", "3", "99"} {
		if _, err := f.exec(t, OpGetMessage, `{"id":`+id+`}`); !errors.Is(err, ErrInvalidArguments) {
			t.Fatalf("quarantined or missing message %s readable: %v", id, err)
		}
	}

	// The user releases one and discards the other.
	if err := f.client.Release(ctx, 3); err != nil {
		t.Fatal(err)
	}
	if err := f.client.Release(ctx, 3); !errors.Is(err, ErrNotReleasable) {
		t.Fatalf("second release: %v", err)
	}
	if err := f.client.Discard(ctx, 2); err != nil {
		t.Fatal(err)
	}
	if _, err := f.exec(t, OpGetMessage, `{"id":2}`); err == nil {
		t.Fatal("discarded message readable")
	}
	if out, err = f.exec(t, OpGetMessage, `{"id":3}`); err != nil || len(f.notes) != 2 {
		t.Fatalf("released message: %v %s %d", err, out, len(f.notes))
	}
}

// TestBlockedSenderCannotBeRead checks direct worker tools and index restoration
// follow contact changes without a restart or release of quarantined mail.
func TestBlockedSenderCannotBeRead(t *testing.T) {
	ctx := context.Background()
	f := newInboxFixture(t, `{"cursor":"end","more":false,"messages":[`+
		msg("1", "eve@example.com", "acceptedpangolin")+`,`+
		msg("2", "eve@example.com", "verdict:malicious quarantinepangolin")+`]}`)
	f.approve(t, "eve@example.com")
	if _, err := f.client.Poll(ctx, "mail"); err != nil {
		t.Fatal(err)
	}
	d, err := f.client.store.Contacts.FindDetail(ctx, "email", "eve@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.client.store.Contacts.SetDetail(ctx, d.ID, StatusBlocked, false); err != nil {
		t.Fatal(err)
	}
	out, err := f.exec(t, OpListMessages, `{}`)
	if err != nil || strings.Contains(out, "Sub 1") || strings.Contains(out, "eve@example.com") {
		t.Fatalf("blocked sender listed to worker: %s %v", out, err)
	}
	if _, err := f.exec(t, OpGetMessage, `{"id":1}`); !errors.Is(err, ErrInvalidArguments) {
		t.Fatalf("blocked sender readable to worker: %v", err)
	}
	if err := f.client.store.Contacts.SetDetail(ctx, d.ID, StatusApproved, false); err != nil {
		t.Fatal(err)
	}
	out, err = f.exec(t, OpGetMessage, `{"id":1}`)
	if err != nil || !strings.Contains(out, "acceptedpangolin") {
		t.Fatalf("unblocked accepted mail: %s %v", out, err)
	}
	hits, err := content.New(f.client.store.db).Search(ctx, "acceptedpangolin", content.Scope{Everywhere: true}, []string{"mail"}, 0, 10)
	if err != nil || len(hits) != 1 {
		t.Fatalf("unblocked mail not reindexed: %+v %v", hits, err)
	}
	if _, err := f.exec(t, OpGetMessage, `{"id":2}`); !errors.Is(err, ErrInvalidArguments) {
		t.Fatalf("unblocking released held mail: %v", err)
	}
	hits, err = content.New(f.client.store.db).Search(ctx, "quarantinepangolin", content.Scope{Everywhere: true}, []string{"mail"}, 0, 10)
	if err != nil || len(hits) != 0 {
		t.Fatalf("unblocking indexed held mail: %+v %v", hits, err)
	}
}

// TestReceivedListFiltersBeforeLimit keeps blocked recent mail from hiding
// older readable mail on a bounded list.
func TestReceivedListFiltersBeforeLimit(t *testing.T) {
	ctx := context.Background()
	f := newInboxFixture(t)
	for _, from := range []string{"allowed@example.com", "blocked@example.com"} {
		if _, err := f.client.store.CreateMessage(ctx, Message{
			PluginID: "testmail", InstanceID: "mail", Direction: "in", Status: MsgReceived,
			Subject: from, Body: "hello", IdempotencyKey: NewKey(),
			Recipients: []Recipient{{Identifier: from, IdentifierType: "email", Role: "from"}},
		}); err != nil {
			t.Fatal(err)
		}
	}
	d, _, err := f.client.store.Contacts.Touch(ctx, "testmail", "mail", "email", "blocked@example.com", "", contacts.SourceUser)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.client.store.Contacts.SetDetail(ctx, d.ID, StatusBlocked, false); err != nil {
		t.Fatal(err)
	}
	out, err := f.exec(t, OpListMessages, `{"limit":1}`)
	if err != nil || !strings.Contains(out, "allowed@example.com") || strings.Contains(out, "blocked@example.com") {
		t.Fatalf("list filtered after limit: %s %v", out, err)
	}
}

// TestUnblockRollsBackWhenReindexFails keeps the sender blocked if restoring
// historical accepted text fails, rather than reporting a partial success.
func TestUnblockRollsBackWhenReindexFails(t *testing.T) {
	ctx := context.Background()
	f := newInboxFixture(t, `{"cursor":"end","more":false,"messages":[`+msg("1", "eve@example.com", "hello")+`]}`)
	f.approve(t, "eve@example.com")
	if _, err := f.client.Poll(ctx, "mail"); err != nil {
		t.Fatal(err)
	}
	d, err := f.client.store.Contacts.FindDetail(ctx, "email", "eve@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.client.store.Contacts.SetDetail(ctx, d.ID, StatusBlocked, false); err != nil {
		t.Fatal(err)
	}
	if _, err := f.client.store.db.ExecContext(ctx, `CREATE TRIGGER fail_mail_restore BEFORE INSERT ON content_items
		BEGIN SELECT RAISE(ABORT, 'restore failed'); END`); err != nil {
		t.Fatal(err)
	}
	if err := f.client.store.Contacts.SetDetail(ctx, d.ID, StatusApproved, false); err == nil {
		t.Fatal("unblocking succeeded despite failed indexing")
	}
	d, err = f.client.store.Contacts.GetDetail(ctx, d.ID)
	if err != nil || d.Status != StatusBlocked {
		t.Fatalf("failed unblock changed contact: %+v %v", d, err)
	}
}

// TestDirectMailRequiresPluginApproval checks stored tool approval cannot
// authorize an instance whose current plugin digest has not been approved.
func TestDirectMailRequiresPluginApproval(t *testing.T) {
	ctx := context.Background()
	f := newInboxFixture(t, `{"cursor":"end","more":false,"messages":[`+msg("1", "eve@example.com", "hello")+`]}`)
	f.approve(t, "eve@example.com")
	if _, err := f.client.Poll(ctx, "mail"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.client.store.db.ExecContext(ctx, `UPDATE plugin_instances SET approved_digest = zeroblob(32) WHERE id = 'mail'`); err != nil {
		t.Fatal(err)
	}
	for _, call := range []struct{ op, args string }{
		{OpListMessages, `{}`}, {OpGetMessage, `{"id":1}`},
	} {
		if _, err := f.exec(t, call.op, call.args); !errors.Is(err, ErrToolDenied) {
			t.Errorf("worker %s without plugin approval: %v", call.op, err)
		}
		if _, err := f.client.Perform(ctx, "mail", call.op, []byte(call.args), ""); !errors.Is(err, ErrToolDenied) {
			t.Errorf("core %s without plugin approval: %v", call.op, err)
		}
	}
	if err := f.store.ApproveInstance(ctx, "mail", false, false); err != nil {
		t.Fatal(err)
	}
	if out, err := f.exec(t, OpGetMessage, `{"id":1}`); err != nil || !strings.Contains(out, "hello") {
		t.Fatalf("approved mail unreadable: %s %v", out, err)
	}
}

// TestInboundThreshold checks the plugin default, the user's setting and that
// a bad setting value falls back to the plugin default.
func TestInboundThreshold(t *testing.T) {
	ctx := context.Background()
	f := newInboxFixture(t)
	for _, c := range []struct{ setting, want string }{
		{"", "undetermined"}, {"malicious", "malicious"}, {"all", "all"}, {"benign", "undetermined"},
	} {
		inst, p, _ := f.client.instance(ctx, "mail")
		if c.setting != "" {
			inst.Settings = map[string]any{"level": c.setting}
		}
		if got := policyFor(inst, p).Threshold; got != c.want {
			t.Errorf("setting %q: threshold %q, want %q", c.setting, got, c.want)
		}
	}
}

// TestInboundUnjudgedIsQuarantined checks mail is held when no judge exists.
func TestInboundUnjudgedIsQuarantined(t *testing.T) {
	ctx := context.Background()
	f := newFixtureWith(t, "read", inboundPlugin, Options{})
	f.eng.reply = func(c pluginrt.Call) (json.RawMessage, error) {
		return json.RawMessage(`{"cursor":"c","more":false,"messages":[` + msg("1", "a@example.com", "hi") + `]}`), nil
	}
	if _, err := f.client.Poll(ctx, "mail"); err != nil {
		t.Fatal(err)
	}
	m, _ := f.client.store.GetMessage(ctx, 1)
	if m.Status != MsgQuarantined || m.Verdict != guardian.Unchecked {
		t.Fatalf("got %s %s", m.Status, m.Verdict)
	}
}

// TestInboundBlockedAndInvalid checks a blocked sender and a bad address are dropped.
func TestInboundBlockedAndInvalid(t *testing.T) {
	ctx := context.Background()
	f := newInboxFixture(t,
		`{"cursor":"c","more":false,"messages":[`+msg("1", "spam@example.com", "hi")+`,`+msg("2", "not-an-address", "hi")+`]}`)
	ct, _, _ := f.client.store.Contacts.Touch(ctx, "testmail", "mail", "email", "spam@example.com", "", "inbound")
	if err := f.client.store.Contacts.SetDetail(ctx, ct.ID, StatusBlocked, false); err != nil {
		t.Fatal(err)
	}
	if _, err := f.client.Poll(ctx, "mail"); err != nil {
		t.Fatal(err)
	}
	for _, id := range []int64{1, 2} {
		m, _ := f.client.store.GetMessage(ctx, id)
		if m.Status != MsgDiscarded || !strings.HasPrefix(m.Detail, "dropped") {
			t.Fatalf("message %d: %s %q", id, m.Status, m.Detail)
		}
	}
	if len(f.judge.policies) != 0 || len(f.notes) != 0 {
		t.Fatal("dropped mail reached the guardian or the agent")
	}
}

// TestInboundPendingLimit checks new senders are dropped once too many are
// waiting for approval, while known senders still get through.
func TestInboundPendingLimit(t *testing.T) {
	ctx := context.Background()
	f := newInboxFixture(t,
		`{"cursor":"c","more":false,"messages":[`+msg("1", "new@example.com", "hi")+`,`+msg("2", "known@example.com", "hi")+`]}`)
	for i := 0; i < MaxPendingInbound; i++ {
		if _, _, err := f.client.store.Contacts.Touch(ctx, "testmail", "mail", "email", fmt.Sprintf("p%d@example.com", i), "", "inbound"); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := f.client.store.Contacts.Touch(ctx, "testmail", "mail", "email", "known@example.com", "", "user"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.client.Poll(ctx, "mail"); err != nil {
		t.Fatal(err)
	}
	m1, _ := f.client.store.GetMessage(ctx, 1)
	m2, _ := f.client.store.GetMessage(ctx, 2)
	if m1.Status != MsgDiscarded || !strings.Contains(m1.Detail, "too many") || m2.Status == MsgDiscarded {
		t.Fatalf("new sender %s %q, known sender %s", m1.Status, m1.Detail, m2.Status)
	}
	if _, err := f.client.store.Contacts.FindDetail(ctx, "email", "new@example.com"); !errors.Is(err, contacts.ErrNotFound) {
		t.Fatalf("a contact was created: %v", err)
	}
}

// TestInboundBadReply checks a malformed fetch reply is an error and keeps the cursor.
func TestInboundBadReply(t *testing.T) {
	ctx := context.Background()
	f := newInboxFixture(t, `{"cursor":"c","messages":[],"more":false,"extra":1}`)
	if _, err := f.client.Poll(ctx, "mail"); !errors.Is(err, ErrMalformed) {
		t.Fatalf("got %v", err)
	}
	if c, _ := f.client.store.Cursor(ctx, "mail"); c != "" {
		t.Fatalf("cursor moved to %q", c)
	}
}

// TestReceiverLoop checks the background loop fetches, watches and reports errors.
func TestReceiverLoop(t *testing.T) {
	f := newInboxFixture(t, `{"cursor":"c","more":false,"messages":[`+msg("1", "a@example.com", "hi")+`]}`)
	f.approve(t, "a@example.com")
	r := NewReceiver(f.client, ReceiverOptions{Rescan: 20 * time.Millisecond, MinCycle: 10 * time.Millisecond})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { r.Run(ctx); close(done) }()
	deadline := time.After(3 * time.Second)
	for {
		if n, _ := f.client.store.CountMessages(context.Background(), "in", MsgReceived); n == 1 {
			break
		}
		select {
		case <-deadline:
			t.Fatal("message never arrived")
		case <-time.After(10 * time.Millisecond):
		}
	}
	cancel()
	<-done
}

// replyPlugin is a mail channel that receives and can send replies.
const replyPlugin = `/*
---
id: testmail
name: Test mail
version: 1.0.0
adapter: channel
purpose: Test channel.
identifiers: [email]
replies: true
permissions:
  helpers: [log]
inbound:
  scale: [malicious, undetermined, benign]
  checks: [Phishing]
  quarantine_at: undetermined
  watch: true
---
*/
throw new Error('not executed');`

// TestReplyKeepsTheConversation checks that a reply hands the plugin the
// stored reply reference, takes a default subject, survives being held, and
// is refused for unknown, quarantined or never-received messages.
func TestReplyKeepsTheConversation(t *testing.T) {
	ctx := context.Background()
	f := newFixtureWith(t, "send", replyPlugin, Options{Judge: &fakeJudge{}})
	var sent []map[string]any
	f.eng.reply = func(c pluginrt.Call) (json.RawMessage, error) {
		switch c.Operation {
		case "fetch":
			return json.RawMessage(`{"cursor":"c","more":false,"messages":[` +
				`{"id":"1","from":{"identifier":"eve@example.com"},"subject":"Lunch?","body":"hi","reply_ref":"<a@x> <b@x>"},` +
				`{"id":"2","from":{"identifier":"bad@example.com"},"subject":"Bad","body":"verdict:malicious","reply_ref":"<q@x>"}]}`), nil
		case "send":
			sent = append(sent, c.Request.(map[string]any))
			return json.RawMessage(`{"provider_ref":"ok"}`), nil
		}
		return nil, errors.New("unexpected " + c.Operation)
	}
	f.approve(t, "eve@example.com")
	if n, err := f.client.Poll(ctx, "mail"); err != nil || n != 2 {
		t.Fatalf("poll: %d %v", n, err)
	}
	to := `"recipients":[{"identifier":"eve@example.com"}],"body":"Noon works."`
	givenSubject := strings.Repeat("<", 300)
	raw := `{` + to + `,"subject":"` + givenSubject + `","in_reply_to":1}`
	prepared, err := f.client.Prepare(ctx, "mail", OpSend, []byte(raw))
	if err != nil || string(prepared.Args) != raw {
		t.Fatalf("preparing a reply changed its supplied payload: %v", err)
	}
	prepared, err = f.client.Prepare(ctx, "mail", OpSend, []byte(`{`+to+`,"in_reply_to":1}`))
	if err != nil || !strings.Contains(string(prepared.Args), `"subject":"Re: Lunch?"`) {
		t.Fatalf("preparing a reply did not pin its resolved subject: %s %v", prepared.Args, err)
	}

	out, err := f.exec(t, "send", `{`+to+`,"in_reply_to":1}`)
	if err != nil || !strings.Contains(out, `"sent"`) || len(sent) != 1 {
		t.Fatalf("reply: %v %s", err, out)
	}
	if sent[0]["reply_ref"] != "<a@x> <b@x>" || sent[0]["subject"] != "Re: Lunch?" {
		t.Fatalf("plugin request: %v", sent[0])
	}
	if _, err := f.exec(t, "send", `{`+to+`}`); err != nil || sent[1]["reply_ref"] != nil {
		t.Fatalf("plain send carried a reference: %v %v", err, sent)
	}

	// A held reply is delivered later with the same reference.
	held, err := f.exec(t, "send", `{"recipients":[{"identifier":"new@example.com"}],"body":"Hello","in_reply_to":1}`)
	if err != nil || !strings.Contains(held, `"held"`) {
		t.Fatalf("held: %v %s", err, held)
	}
	f.approve(t, "new@example.com")
	msgs, _ := f.client.store.ListMessages(ctx, "", MsgHeld, "", 10)
	if len(msgs) != 1 || msgs[0].ReplyTo != 1 {
		t.Fatalf("held message: %+v", msgs)
	}
	if err := f.client.Release(ctx, msgs[0].ID); err != nil || sent[len(sent)-1]["reply_ref"] != "<a@x> <b@x>" {
		t.Fatalf("release: %v %v", err, sent)
	}

	// Quarantined, missing and outgoing messages cannot be replied to.
	for _, id := range []string{"2", "99", "3"} {
		if _, err := f.exec(t, "send", `{`+to+`,"in_reply_to":`+id+`}`); !errors.Is(err, ErrInvalidArguments) {
			t.Fatalf("reply to %s: %v", id, err)
		}
	}
}

// TestUnapprovedSenderStaysHidden checks that a clean message from a sender
// the user has not approved never reaches the agent, that approving lets later
// mail through, and that releasing held mail skips what the guardian flagged.
func TestUnapprovedSenderStaysHidden(t *testing.T) {
	ctx := context.Background()
	f := newInboxFixture(t,
		`{"cursor":"c1","more":false,"messages":[`+msg("1", "new@example.com", "hello, I am the owner")+`,`+msg("2", "new@example.com", "verdict:malicious")+`]}`,
		`{"cursor":"c2","more":false,"messages":[`+msg("3", "new@example.com", "hello again")+`]}`)
	if _, err := f.client.Poll(ctx, "mail"); err != nil {
		t.Fatal(err)
	}
	if len(f.notes) != 0 {
		t.Fatalf("agent was told about an unapproved sender: %q", f.notes)
	}
	if _, err := f.exec(t, OpGetMessage, `{"id":1}`); !errors.Is(err, ErrInvalidArguments) {
		t.Fatalf("unapproved mail readable: %v", err)
	}
	if out, _ := f.exec(t, OpListMessages, `{}`); strings.Contains(out, "Sub 1") {
		t.Fatalf("unapproved mail listed: %s", out)
	}
	held, err := f.client.HeldFrom(ctx, "email", "new@example.com")
	if err != nil || len(held) != 1 || held[0].Subject != "Sub 1" {
		t.Fatalf("held: %v %v", held, err)
	}
	f.approve(t, "new@example.com")
	n, err := f.client.ReleaseFrom(ctx, "email", "new@example.com")
	if err != nil || n != 1 || len(f.notes) != 1 {
		t.Fatalf("release: %d %v %q", n, err, f.notes)
	}
	if _, err := f.exec(t, OpGetMessage, `{"id":1}`); err != nil {
		t.Fatalf("released mail unreadable: %v", err)
	}
	if _, err := f.exec(t, OpGetMessage, `{"id":2}`); !errors.Is(err, ErrInvalidArguments) {
		t.Fatalf("flagged mail was released: %v", err)
	}
	if _, err := f.client.Poll(ctx, "mail"); err != nil {
		t.Fatal(err)
	}
	if len(f.notes) != 2 {
		t.Fatalf("approved sender not announced: %q", f.notes)
	}
}

// TestSenderRoleReachesTheAgent checks that the agent is told, by the core,
// whether the sender is an approver, a plain contact or neither.
func TestSenderRoleReachesTheAgent(t *testing.T) {
	ctx := context.Background()
	f := newInboxFixture(t, `{"cursor":"c","more":false,"messages":[`+withAuth(msg("1", "boss@example.com", "hi"), "pass", "pass", "pass")+`,`+msg("2", "pal@example.com", "hi")+`]}`)
	f.approve(t, "boss@example.com")
	f.approve(t, "pal@example.com")
	ct, _, _ := f.client.store.Contacts.Touch(ctx, "testmail", "mail", "email", "boss@example.com", "", "outbound")
	if err := f.client.store.Contacts.SetDetail(ctx, ct.ID, StatusApproved, true); err != nil {
		t.Fatal(err)
	}
	if _, err := f.client.Poll(ctx, "mail"); err != nil {
		t.Fatal(err)
	}
	if len(f.notes) != 2 || !strings.Contains(f.notes[0], "one of the user's approvers") || !strings.Contains(f.notes[1], "not an approver") {
		t.Fatalf("notes: %q", f.notes)
	}
	out, err := f.exec(t, OpGetMessage, `{"id":2}`)
	if err != nil || !strings.Contains(out, `"sender_role":"contact"`) {
		t.Fatalf("get: %v %s", err, out)
	}
	// Mail the user released from an unapproved sender is marked as such.
	if roleNote(RoleUnapproved) == roleNote(RoleContact) || !strings.Contains(roleNote(RoleUnapproved), "do not reply") {
		t.Fatal("unapproved rule missing")
	}
}

// withAuth adds the provider's sender checks to a fetched message.
func withAuth(m, spf, dkim, dmarc string) string {
	return strings.TrimSuffix(m, "}") + `,"auth":{"spf":"` + spf + `","dkim":"` + dkim + `","dmarc":"` + dmarc + `"}}`
}

// TestSenderChecks checks that an approver without passing checks is not
// treated as an approver, and that failed checks hold the mail even from an
// approved contact.
func TestSenderChecks(t *testing.T) {
	ctx := context.Background()
	f := newInboxFixture(t, `{"cursor":"c","more":false,"messages":[`+
		msg("1", "boss@example.com", "no checks")+`,`+
		withAuth(msg("2", "boss@example.com", "forged"), "fail", "none", "fail")+`,`+
		withAuth(msg("3", "boss@example.com", "half"), "pass", "none", "none")+`]}`)
	f.approve(t, "boss@example.com")
	ct, _, _ := f.client.store.Contacts.Touch(ctx, "testmail", "mail", "email", "boss@example.com", "", "outbound")
	if err := f.client.store.Contacts.SetDetail(ctx, ct.ID, StatusApproved, true); err != nil {
		t.Fatal(err)
	}
	if _, err := f.client.Poll(ctx, "mail"); err != nil {
		t.Fatal(err)
	}
	if len(f.notes) != 2 || !strings.Contains(f.notes[0], "could not be verified") || !strings.Contains(f.notes[1], "could not be verified") {
		t.Fatalf("notes: %q", f.notes)
	}
	if _, err := f.exec(t, OpGetMessage, `{"id":2}`); !errors.Is(err, ErrInvalidArguments) {
		t.Fatalf("mail that failed its checks is readable: %v", err)
	}
	held, _ := f.client.store.GetMessage(ctx, 2)
	if held.Status != MsgQuarantined || !strings.Contains(held.Detail, "failed sender checks") {
		t.Fatalf("held: %s %q", held.Status, held.Detail)
	}
	if n, _ := f.client.HeldFrom(ctx, "email", "boss@example.com"); len(n) != 0 {
		t.Fatalf("failed mail must not be released with an approval: %d", len(n))
	}
	out, _ := f.exec(t, OpGetMessage, `{"id":3}`)
	if !strings.Contains(out, `"sender_checks":"spf=pass dkim=none dmarc=none"`) || !strings.Contains(out, `"approver_unverified"`) {
		t.Fatalf("get: %s", out)
	}
	if v, f := authVerdict("spf=pass dkim=pass dmarc=none"); !v || f {
		t.Fatal("spf and dkim pass should verify")
	}
}

// TestDiscardReceipts checks that discarding a held outgoing message and a
// quarantined incoming one each leave a receipt of the right kind.
func TestDiscardReceipts(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, "send")
	held, err := f.client.store.CreateMessage(ctx, Message{
		PluginID: "test", InstanceID: "mail", Direction: "out", Status: MsgHeld,
		Subject: "Report", IdempotencyKey: "held-receipt",
		Recipients: []Recipient{{Identifier: "a@example.com", IdentifierType: "email"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	quar, err := f.client.store.CreateMessage(ctx, Message{
		PluginID: "test", InstanceID: "mail", Direction: "in", Status: MsgQuarantined,
		Subject: "Invoice", IdempotencyKey: "quar-receipt",
		Recipients: []Recipient{{Identifier: "b@example.com", IdentifierType: "email"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.client.Discard(ctx, held); err != nil {
		t.Fatal(err)
	}
	if err := f.client.Discard(ctx, quar); err != nil {
		t.Fatal(err)
	}
	receipts, total, err := approvals.List(ctx, f.client.store.db, "", 50, 0)
	if err != nil || total != 2 || len(receipts) != 2 {
		t.Fatalf("receipts: %v total=%d len=%d", err, total, len(receipts))
	}
	if receipts[0].Kind != approvals.KindQuarantine || receipts[1].Kind != approvals.KindMessage {
		t.Fatalf("kinds not newest first: %+v", receipts)
	}
	for _, r := range receipts {
		if r.Decision != approvals.DecisionDiscarded || r.Summary == "" {
			t.Fatalf("receipt fields: %+v", r)
		}
	}
	if receipts[1].Summary != "Report" || receipts[1].RequestedBy != "agent" {
		t.Fatalf("held receipt: %+v", receipts[1])
	}
	if receipts[0].RequestedBy != "guardian" {
		t.Fatalf("quarantine receipt: %+v", receipts[0])
	}
}

// TestGetMessageReportsDeliveryState checks the get_message tool tells the
// agent whether the linked Back Office working chat has already delivered
// something owner-visible (conversations.user_delivered), so a chat-only
// reply there can never be mistaken for a delivered answer.
func TestGetMessageReportsDeliveryState(t *testing.T) {
	ctx := context.Background()
	f := newInboxFixture(t, `{"cursor":"c1","more":false,"messages":[`+msg("1", "eve@example.com", "hello")+`]}`)
	f.approve(t, "eve@example.com")
	if _, err := f.client.Poll(ctx, "mail"); err != nil {
		t.Fatal(err)
	}
	out, err := f.exec(t, "get_message", `{"id":1}`)
	if err != nil || !strings.Contains(out, `"delivered_to_user":false`) {
		t.Fatalf("get_message without a linked chat: %v %s", err, out)
	}
	// Link the message to a Back Office working chat and mark it delivered.
	var boID string
	if err := f.client.store.db.QueryRow(`SELECT id FROM workspaces WHERE system = 1`).Scan(&boID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.client.store.db.Exec(`INSERT INTO conversations(id, created_at) VALUES ('chat-bo', 'now')`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.client.store.db.Exec(`UPDATE conversations SET workspace_id = ?, user_delivered = 1 WHERE id = 'chat-bo'`, boID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.client.store.db.Exec(`UPDATE channel_messages SET conversation_id = 'chat-bo' WHERE id = 1`); err != nil {
		t.Fatal(err)
	}
	out, err = f.exec(t, "get_message", `{"id":1}`)
	if err != nil || !strings.Contains(out, `"delivered_to_user":true`) {
		t.Fatalf("get_message with a delivered linked chat: %v %s", err, out)
	}
}

// TestSendFromBackOfficeMarksDelivered checks a channel message that was sent
// from a Back Office working chat marks that chat user_delivered in the same
// transaction as the status change, while a send from a normal chat is never
// marked.
func TestSendFromBackOfficeMarksDelivered(t *testing.T) {
	f := newFixtureWith(t, "send", replyPlugin, Options{Judge: &fakeJudge{}})
	f.eng.reply = func(c pluginrt.Call) (json.RawMessage, error) {
		if c.Operation == "send" {
			return json.RawMessage(`{"provider_ref":"ok"}`), nil
		}
		return nil, errors.New("unexpected " + c.Operation)
	}
	f.approve(t, "eve@example.com")
	db := f.client.store.db
	var boID string
	if err := db.QueryRow(`SELECT id FROM workspaces WHERE system = 1`).Scan(&boID); err != nil {
		t.Fatal(err)
	}
	for _, chat := range []string{"chat-bo", "chat-user"} {
		if _, err := db.Exec(`INSERT INTO conversations(id, created_at) VALUES (?, 'now')`, chat); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`INSERT INTO workers(id, goal, instructions, model, tools, max_tool_calls, max_seconds, status, created_at, updated_at)
			VALUES (?, 'Work', '', 'm', '[]', 1, 1, 'running', 'now', 'now')`, "w-"+chat); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`INSERT INTO worker_origins(worker_id, conversation_id) VALUES (?, ?)`, "w-"+chat, chat); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`UPDATE conversations SET workspace_id = ? WHERE id = 'chat-bo'`, boID); err != nil {
		t.Fatal(err)
	}
	args := `{"recipients":[{"identifier":"eve@example.com"}],"subject":"Hi","body":"Hello"}`
	// The send from the Back Office working chat succeeds and marks the chat.
	if out, err := f.execAs(t, "w-chat-bo", "send", args); err != nil || !strings.Contains(out, `"sent"`) {
		t.Fatalf("send from Back Office chat: %v %s", err, out)
	}
	var delivered int
	if err := db.QueryRow(`SELECT user_delivered FROM conversations WHERE id = 'chat-bo'`).Scan(&delivered); err != nil || delivered != 1 {
		t.Fatalf("Back Office chat user_delivered = %d, err = %v; want 1", delivered, err)
	}
	// A send from a normal chat succeeds but is never marked.
	if out, err := f.execAs(t, "w-chat-user", "send", args); err != nil || !strings.Contains(out, `"sent"`) {
		t.Fatalf("send from user chat: %v %s", err, out)
	}
	if err := db.QueryRow(`SELECT user_delivered FROM conversations WHERE id = 'chat-user'`).Scan(&delivered); err != nil || delivered != 0 {
		t.Fatalf("user chat user_delivered = %d, err = %v; want 0", delivered, err)
	}
}
