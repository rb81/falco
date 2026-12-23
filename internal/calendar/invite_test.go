// These tests cover calendar invitations: attendees on events, holding actions
// until contacts are approved, blocked contacts, the two sending routes, the
// on/off switch, supersede and expiry, and the refresh notes. They run the
// real bundled plugin against the fake server in calendar_test.go.
package calendar

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"falco/internal/contacts"
	"falco/internal/pluginmeta"
)

const newMeeting = `{"calendar_id":"/cal/work/","title":"Kickoff","start":"2026-12-20T09:30:00","end":"2026-12-20T10:00:00",
	"timezone":"Europe/London","attendees":[{"email":"Ann@Example.com","name":"Ann"}]}`

// approve marks an address as an approved contact.
func approve(t *testing.T, f *fixture, addr string) {
	t.Helper()
	ctx := context.Background()
	d, _, err := f.contacts.Touch(ctx, "p", "cal", "email", addr, "", contacts.SourceOutbound)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.contacts.SetDetail(ctx, d.ID, contacts.Approved, true); err != nil {
		t.Fatal(err)
	}
}

// setStatus sets the contact status of an address.
func setStatus(t *testing.T, f *fixture, addr, status string) {
	t.Helper()
	ctx := context.Background()
	d, _, err := f.contacts.Touch(ctx, "p", "cal", "email", addr, "", contacts.SourceOutbound)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.contacts.SetDetail(ctx, d.ID, status, true); err != nil {
		t.Fatal(err)
	}
}

// useMail selects the mail account as the sending route.
func useMail(t *testing.T, f *fixture) {
	t.Helper()
	if _, err := f.client.UpdateSettings(context.Background(), "cal", SettingsUpdate{MailInstanceID: strPtr("smtp1")}); err != nil {
		t.Fatal(err)
	}
}

func strPtr(s string) *string { return &s }

// objectText returns the stored text of the only object that mentions a word.
func (f *fixture) objectWith(word string) string {
	f.srv.mu.Lock()
	defer f.srv.mu.Unlock()
	for _, o := range f.srv.objects {
		if strings.Contains(o.text, word) {
			return o.text
		}
	}
	return ""
}

func TestInviteServerRoute(t *testing.T) {
	f := newFixture(t, pluginmeta.AccessFull)
	f.srv.scheduling = true
	approve(t, f, "ann@example.com")
	out := payload(t, mustExec(t, f, OpCreateEvent, newMeeting))
	if out["invitations"] != "sent by the calendar server" {
		t.Fatalf("result: %v", out)
	}
	txt := strings.ReplaceAll(f.objectWith("Kickoff"), "\r\n ", "")
	for _, w := range []string{"ORGANIZER", "mailto:me@example.com", "ATTENDEE", "mailto:ann@example.com", "PARTSTAT=NEEDS-ACTION", "SEQUENCE:0"} {
		if !strings.Contains(txt, w) {
			t.Fatalf("missing %q in %s", w, txt)
		}
	}
	if f.mail.count() != 0 {
		t.Fatal("server route must not send mail")
	}
	st, _ := f.client.Settings(context.Background(), "cal")
	if st.ServerSends != SendsYes {
		t.Fatalf("probe: %+v", st)
	}
}

func TestInviteMailRouteAndSequence(t *testing.T) {
	f := newFixture(t, pluginmeta.AccessFull)
	approve(t, f, "ann@example.com")
	// No route yet: not sending, no account chosen.
	if _, err := f.exec(t, OpCreateEvent, newMeeting); !errors.Is(err, ErrNoInviteRoute) {
		t.Fatalf("want no route, got %v", err)
	}
	useMail(t, f)
	out := payload(t, mustExec(t, f, OpCreateEvent, newMeeting))
	ev := out["event"].(map[string]any)
	if out["invitations"] != "sent by email" || f.mail.count() != 1 {
		t.Fatalf("result %v, mails %d", out, f.mail.count())
	}
	m := f.mail.sent[0]
	if m.Method != "REQUEST" || !strings.Contains(m.ICS, "METHOD:REQUEST") || !strings.Contains(m.ICS, "ORGANIZER") ||
		!strings.Contains(m.ICS, "sender@example.org") || m.Recipients[0].Email != "ann@example.com" {
		t.Fatalf("mail: %+v", m)
	}
	uid := between(m.ICS, "UID:", "\r\n")

	// An update mails again with the same UID and a higher SEQUENCE.
	id := ev["id"].(string)
	etag := ev["etag"].(string)
	mustExec(t, f, OpUpdateEvent, `{"id":"`+id+`","etag":`+jsonString(etag)+`,"changes":{"title":"Kickoff 2"}}`)
	if f.mail.count() != 2 {
		t.Fatalf("mails %d", f.mail.count())
	}
	m2 := f.mail.sent[1]
	if between(m2.ICS, "UID:", "\r\n") != uid || !strings.Contains(m2.ICS, "SEQUENCE:1") || m2.Key == m.Key {
		t.Fatalf("update mail: %s", m2.ICS)
	}

	// Delete sends a cancellation.
	cur := payload(t, mustExec(t, f, OpGetEvent, `{"id":"`+id+`"}`))["event"].(map[string]any)
	mustExec(t, f, OpDeleteEvent, `{"id":"`+id+`","etag":`+jsonString(cur["etag"].(string))+`}`)
	if f.mail.count() != 3 || f.mail.sent[2].Method != "CANCEL" || !strings.Contains(f.mail.sent[2].ICS, "STATUS:CANCELLED") {
		t.Fatalf("cancel mail: %+v", f.mail.sent)
	}
}

func TestInviteMailFailureIsAWarning(t *testing.T) {
	f := newFixture(t, pluginmeta.AccessFull)
	approve(t, f, "ann@example.com")
	useMail(t, f)
	f.mail.fail = true
	out := payload(t, mustExec(t, f, OpCreateEvent, newMeeting))
	if s, _ := out["invitations"].(string); !strings.HasPrefix(s, "NOT sent") {
		t.Fatalf("result: %v", out)
	}
	if f.objectWith("Kickoff") == "" {
		t.Fatal("the event should still be saved")
	}
}

func TestHeldUntilApprovedThenSentOnce(t *testing.T) {
	f := newFixture(t, pluginmeta.AccessFull)
	useMail(t, f)
	out := payload(t, mustExec(t, f, OpCreateEvent, newMeeting))
	if out["held"] != true || f.objectWith("Kickoff") != "" || f.mail.count() != 0 {
		t.Fatalf("should be held: %v", out)
	}
	ctx := context.Background()
	acts, _ := f.client.Actions(ctx, "cal", 10)
	if len(acts) != 1 || acts[0].State != StateHeld {
		t.Fatalf("actions: %+v", acts)
	}
	f.client.Release(ctx, "ann@example.com") // still pending: nothing happens
	if f.objectWith("Kickoff") != "" {
		t.Fatal("ran while pending")
	}
	approve(t, f, "ann@example.com")
	f.client.Release(ctx, "ann@example.com")
	f.client.Release(ctx, "ann@example.com") // a second release must not run it again
	if f.objectWith("Kickoff") == "" || f.mail.count() != 1 {
		t.Fatalf("event %q mails %d", f.objectWith("Kickoff"), f.mail.count())
	}
	acts, _ = f.client.Actions(ctx, "cal", 10)
	if acts[0].State != StateDone {
		t.Fatalf("state %s", acts[0].State)
	}
	ch := payload(t, mustExec(t, f, OpListChanges, `{}`))["changes"].([]any)
	if len(ch) == 0 || ch[0].(map[string]any)["kind"] != "action_done" {
		t.Fatalf("changes: %v", ch)
	}
}

func TestBlockedContactBlocksAction(t *testing.T) {
	f := newFixture(t, pluginmeta.AccessFull)
	useMail(t, f)
	setStatus(t, f, "ann@example.com", contacts.Blocked)
	if _, err := f.exec(t, OpCreateEvent, newMeeting); !errors.Is(err, ErrContactBlocked) {
		t.Fatalf("want blocked, got %v", err)
	}
	if f.objectWith("Kickoff") != "" || f.mail.count() != 0 {
		t.Fatal("nothing may happen")
	}
}

func TestBlockedWhileHeld(t *testing.T) {
	f := newFixture(t, pluginmeta.AccessFull)
	useMail(t, f)
	mustExec(t, f, OpCreateEvent, newMeeting)
	setStatus(t, f, "ann@example.com", contacts.Blocked)
	f.client.Release(context.Background(), "ann@example.com")
	acts, _ := f.client.Actions(context.Background(), "cal", 10)
	if acts[0].State != StateBlocked || f.objectWith("Kickoff") != "" {
		t.Fatalf("state %s", acts[0].State)
	}
}

func TestInviteSwitchOff(t *testing.T) {
	f := newFixture(t, pluginmeta.AccessFull)
	off := false
	if _, err := f.client.UpdateSettings(context.Background(), "cal", SettingsUpdate{InviteEnabled: &off}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.exec(t, OpCreateEvent, newMeeting); !errors.Is(err, ErrInvitesOff) {
		t.Fatalf("want switch off, got %v", err)
	}
	// Events without attendees still work.
	mustExec(t, f, OpCreateEvent, `{"calendar_id":"/cal/work/","title":"Solo","start":"2026-12-21T09:00:00Z","end":"2026-12-21T10:00:00Z"}`)
}

func TestNewerActionSupersedesHeld(t *testing.T) {
	f := newFixture(t, pluginmeta.AccessFull)
	f.srv.scheduling = true
	f.srv.seed("/cal/work/m.ics", strings.Replace(seedEvent, "UID:seed-1", "UID:m\nORGANIZER:mailto:me@example.com\nATTENDEE;CN=Bob:mailto:bob@example.com", 1))
	ev := payload(t, mustExec(t, f, OpGetEvent, `{"id":"/cal/work/m.ics"}`))["event"].(map[string]any)
	et := jsonString(ev["etag"].(string))
	args := func(title string) string {
		return `{"id":"/cal/work/m.ics","etag":` + et + `,"changes":{"title":"` + title + `","attendees":[{"email":"carl@example.com"}]}}`
	}
	mustExec(t, f, OpUpdateEvent, args("One"))
	mustExec(t, f, OpUpdateEvent, args("Two"))
	acts, _ := f.client.Actions(context.Background(), "cal", 10)
	held, superseded := 0, 0
	for _, a := range acts {
		switch a.State {
		case StateHeld:
			held++
		case StateSuperseded:
			superseded++
		}
	}
	if held != 1 || superseded != 1 {
		t.Fatalf("held %d superseded %d", held, superseded)
	}
}

func TestHeldActionExpires(t *testing.T) {
	f := newFixture(t, pluginmeta.AccessFull)
	useMail(t, f)
	mustExec(t, f, OpCreateEvent, newMeeting)
	past := nowText(time.Now().Add(-time.Hour))
	if _, err := f.db.Exec(`UPDATE calendar_actions SET expires_at = ?`, past); err != nil {
		t.Fatal(err)
	}
	if err := f.client.Housekeeping(context.Background()); err != nil {
		t.Fatal(err)
	}
	acts, _ := f.client.Actions(context.Background(), "cal", 10)
	if acts[0].State != StateExpired {
		t.Fatalf("state %s", acts[0].State)
	}
}

func TestInvalidAttendees(t *testing.T) {
	f := newFixture(t, pluginmeta.AccessFull)
	for _, a := range []string{`[{"email":"not an address"}]`, `[{"email":"a@b.com"},{"email":"A@B.com"}]`} {
		_, err := f.exec(t, OpCreateEvent, `{"calendar_id":"/cal/work/","title":"x","start":"2026-12-20T09:30:00","end":"2026-12-20T10:00:00","attendees":`+a+`}`)
		if !errors.Is(err, ErrInvalidArguments) {
			t.Fatalf("%s: want invalid arguments, got %v", a, err)
		}
	}
}

func TestRefreshRecordsChanges(t *testing.T) {
	f := newFixture(t, pluginmeta.AccessFull)
	ctx := context.Background()
	soon := time.Now().UTC().Add(48 * time.Hour)
	text := strings.NewReplacer("20261215T100000", soon.Format("20060102T150405"), "20261215T110000", soon.Add(time.Hour).Format("20060102T150405"),
		"TZID=Europe/London", "TZID=UTC", "UID:seed-1", "UID:r1\nORGANIZER:mailto:me@example.com\nATTENDEE;PARTSTAT=NEEDS-ACTION:mailto:bob@example.com").Replace(seedEvent)
	f.srv.seed("/cal/work/r.ics", text)
	if err := f.client.RefreshNow(ctx, "cal"); err != nil { // first read: no notes
		t.Fatal(err)
	}
	if n := changeCount(f); n != 0 {
		t.Fatalf("first refresh wrote %d notes", n)
	}
	f.srv.seed("/cal/work/r.ics", strings.Replace(text, "PARTSTAT=NEEDS-ACTION", "PARTSTAT=ACCEPTED", 1))
	if err := f.client.RefreshNow(ctx, "cal"); err != nil {
		t.Fatal(err)
	}
	f.srv.mu.Lock()
	delete(f.srv.objects, "/cal/work/r.ics")
	f.srv.mu.Unlock()
	if err := f.client.RefreshNow(ctx, "cal"); err != nil {
		t.Fatal(err)
	}
	ch := payload(t, mustExec(t, f, OpListChanges, `{}`))["changes"].([]any)
	kinds := ""
	for _, c := range ch {
		kinds += c.(map[string]any)["kind"].(string) + ","
	}
	if !strings.Contains(kinds, "response_changed") || !strings.Contains(kinds, "event_removed") {
		t.Fatalf("kinds: %s", kinds)
	}
}

// changeCount counts stored change notes.
func changeCount(f *fixture) int {
	var n int
	_ = f.db.QueryRow(`SELECT COUNT(*) FROM calendar_changes`).Scan(&n)
	return n
}

// between returns the text between two markers.
func between(s, a, b string) string {
	i := strings.Index(s, a)
	if i < 0 {
		return ""
	}
	s = s[i+len(a):]
	if j := strings.Index(s, b); j >= 0 {
		return s[:j]
	}
	return s
}

// jsonString quotes a string for JSON.
func jsonString(s string) string { return `"` + strings.ReplaceAll(s, `"`, `\"`) + `"` }

func TestServerSendsDetectionAndOverride(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, pluginmeta.AccessFull)
	// Only a schedule inbox, no mailto: the login address becomes the organizer.
	f.srv.inboxOnly = true
	st, err := f.client.Probe(ctx, "cal")
	if err != nil || st.ServerSends != SendsYes || st.Organizer != testUser {
		t.Fatalf("probe %+v %v", st, err)
	}
	// A server that is not detected as sending can be overridden by the user.
	g := newFixture(t, pluginmeta.AccessFull)
	if st, _ = g.client.Probe(ctx, "cal"); st.ServerSends != SendsNo {
		t.Fatalf("plain server detected as sending: %+v", st)
	}
	yes := "yes"
	st, err = g.client.UpdateSettings(ctx, "cal", SettingsUpdate{ServerMode: &yes})
	if err != nil || st.ServerSends != SendsYes || st.Detected != SendsNo {
		t.Fatalf("override %+v %v", st, err)
	}
	approve(t, g, "ann@example.com")
	out := payload(t, mustExec(t, g, OpCreateEvent, newMeeting))
	if out["invitations"] != "sent by the calendar server" || g.mail.count() != 0 {
		t.Fatalf("result %v", out)
	}
	bad := "maybe"
	if _, err = g.client.UpdateSettings(ctx, "cal", SettingsUpdate{ServerMode: &bad}); !errors.Is(err, ErrInvalidArguments) {
		t.Fatalf("bad mode: %v", err)
	}
}

// TestApproveHeldSendsInvitation covers the one-click prompt: approving the
// held action approves its attendees and the invitation goes out once.
func TestApproveHeldSendsInvitation(t *testing.T) {
	f := newFixture(t, pluginmeta.AccessFull)
	useMail(t, f)
	mustExec(t, f, OpCreateEvent, newMeeting)
	ctx := context.Background()
	held, err := f.client.Held(ctx)
	if err != nil || len(held) != 1 {
		t.Fatalf("held: %v %v", held, err)
	}
	if err := f.client.ApproveHeld(ctx, held[0].ID); err != nil {
		t.Fatal(err)
	}
	if f.objectWith("Kickoff") == "" || f.mail.count() != 1 {
		t.Fatalf("event %q mails %d", f.objectWith("Kickoff"), f.mail.count())
	}
	if err := f.client.ApproveHeld(ctx, held[0].ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second approve: %v", err)
	}
}

func TestApproveHeldRefusesBlocked(t *testing.T) {
	f := newFixture(t, pluginmeta.AccessFull)
	useMail(t, f)
	mustExec(t, f, OpCreateEvent, newMeeting)
	setStatus(t, f, "ann@example.com", contacts.Blocked)
	held, _ := f.client.Held(context.Background())
	if err := f.client.ApproveHeld(context.Background(), held[0].ID); !errors.Is(err, ErrContactBlocked) {
		t.Fatalf("want blocked, got %v", err)
	}
}

// TestHeldActionRechecksToolApproval checks that a held action re-verifies the
// stored tool approval when it is released, like Execute does on every direct
// call: a revoked approval stops the action instead of running it.
func TestHeldActionRechecksToolApproval(t *testing.T) {
	f := newFixture(t, pluginmeta.AccessFull)
	useMail(t, f)
	mustExec(t, f, OpCreateEvent, newMeeting) // held: ann is not approved yet
	ctx := context.Background()
	if _, err := f.policy.RevokeServer(ctx, "cal"); err != nil {
		t.Fatal(err)
	}
	approve(t, f, "ann@example.com")
	f.client.Release(ctx, "ann@example.com")
	if f.objectWith("Kickoff") != "" || f.mail.count() != 0 {
		t.Fatal("held action ran after its tool approval was revoked")
	}
	acts, _ := f.client.Actions(ctx, "cal", 10)
	if len(acts) != 1 || acts[0].State != StateBlocked {
		t.Fatalf("actions: %+v", acts)
	}
}
