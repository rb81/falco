// These tests cover server quirks found against real providers (Zoho in
// December 2026): objects filed under a UID-derived name with an empty 200
// reply for the requested href, a principal named only at the server root,
// ORGANIZER rewritten to the account with ATTENDEE lines dropped on a write,
// and array arguments sent as strings. They run the real bundled plugin
// against the fake server in calendar_test.go.
package calendar

import (
	"context"
	"errors"
	"strings"
	"testing"

	"falco/internal/pluginmeta"
)

// organizedEvent is an event the account organizes, with one attendee.
const organizedEvent = `BEGIN:VCALENDAR
VERSION:2.0
PRODID:-//Test//EN
BEGIN:VEVENT
UID:organized-1
DTSTAMP:20261201T000000Z
DTSTART:20261222T100000Z
DTEND:20261222T103000Z
SUMMARY:Organized meeting
ORGANIZER:mailto:me@example.com
ATTENDEE;PARTSTAT=ACCEPTED:mailto:ann@example.com
END:VEVENT
END:VCALENDAR
`

// useCollectionURL points the instance at one calendar collection, as a user
// who pastes the calendar address does.
func useCollectionURL(t *testing.T, f *fixture) {
	t.Helper()
	if _, err := f.store.UpdateSettings(context.Background(), "cal",
		map[string]any{"url": f.ts.URL + "/cal/work/", "username": testUser}, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
}

// TestCreateEventOnUidNamingServer covers a server that files a new object
// under a name derived from its UID and answers a GET of the requested href
// with an empty 200 reply: the create must still return the stored event with
// its real id, not a false failure.
func TestCreateEventOnUidNamingServer(t *testing.T) {
	f := newFixture(t, pluginmeta.AccessFull)
	f.srv.uidNames = true
	out := payload(t, mustExec(t, f, OpCreateEvent,
		`{"calendar_id":"/cal/work/","title":"Filed by UID","start":"2026-12-22T14:00:00+04:00","end":"2026-12-22T14:30:00+04:00"}`))
	ev := out["event"].(map[string]any)
	id, _ := ev["id"].(string)
	if !strings.HasSuffix(id, "%40falco.ics") || ev["title"] != "Filed by UID" {
		t.Fatalf("create returned %v", out)
	}
	// The real id works for reading back and listing.
	back := payload(t, mustExec(t, f, OpGetEvent, `{"id":"`+id+`"}`))
	if back["event"].(map[string]any)["title"] != "Filed by UID" {
		t.Fatalf("get_event returned %v", back)
	}
	list := payload(t, mustExec(t, f, OpListEvents,
		`{"calendar_id":"/cal/work/","start":"2026-12-21","end":"2026-12-24"}`))
	events, _ := list["events"].([]any)
	if len(events) != 1 || events[0].(map[string]any)["id"] != id {
		t.Fatalf("list_events returned %v", list)
	}
}

// TestSchedulingFindsPrincipalFromRoot covers a URL that points straight at a
// calendar collection: the scheduling check must find the principal at the
// server root and learn the account's address.
func TestSchedulingFindsPrincipalFromRoot(t *testing.T) {
	f := newFixture(t, pluginmeta.AccessFull)
	f.srv.scheduling = true
	useCollectionURL(t, f)
	st, err := f.client.Probe(context.Background(), "cal")
	if err != nil {
		t.Fatal(err)
	}
	if st.ServerSends != SendsYes || st.Organizer != testUser {
		t.Fatalf("probe found %+v", st)
	}
}

// TestUpdateAttendeesAfterProbeFindsOrganizer reproduces the reported failure:
// an event the integration created, a stored probe result with no organizer
// address, and a URL that names no principal. The ownership check must look
// again, find the account address at the server root and allow the change.
func TestUpdateAttendeesAfterProbeFindsOrganizer(t *testing.T) {
	f := newFixture(t, pluginmeta.AccessFull)
	f.srv.scheduling = true
	useCollectionURL(t, f)
	ctx := context.Background()
	// A stale probe result: server does not send, no organizer address known.
	if err := f.client.saveProbe(ctx, "cal", false, ""); err != nil {
		t.Fatal(err)
	}
	f.srv.seed("/cal/work/organized.ics", organizedEvent)
	approve(t, f, "bob@example.com")
	out := payload(t, mustExec(t, f, OpUpdateEvent,
		`{"id":"/cal/work/organized.ics","changes":{"attendees":[{"email":"bob@example.com"}]}}`))
	if out["invitations"] != "sent by the calendar server" {
		t.Fatalf("result: %v", out)
	}
	if txt := strings.ReplaceAll(f.objectWith("Organized meeting"), "\r\n ", ""); !strings.Contains(txt, "mailto:bob@example.com") {
		t.Fatalf("stored object: %s", txt)
	}
}

// TestNotOrganizerErrorClassification checks that changing the attendees of an
// event someone else organizes is refused as an authorization failure, not as
// invalid arguments, and says who the organizer is.
func TestNotOrganizerErrorClassification(t *testing.T) {
	f := newFixture(t, pluginmeta.AccessFull)
	f.srv.scheduling = true
	other := strings.Replace(organizedEvent, "ORGANIZER:mailto:me@example.com", "ORGANIZER:mailto:other@example.com", 1)
	other = strings.Replace(other, "ATTENDEE;PARTSTAT=ACCEPTED:mailto:ann@example.com", "ATTENDEE;PARTSTAT=ACCEPTED:mailto:me@example.com", 1)
	f.srv.seed("/cal/work/other.ics", other)
	_, err := f.exec(t, OpUpdateEvent,
		`{"id":"/cal/work/other.ics","changes":{"attendees":[{"email":"bob@example.com"}]}}`)
	if !errors.Is(err, ErrNotOrganizer) {
		t.Fatalf("want ErrNotOrganizer, got %v", err)
	}
	if errors.Is(err, ErrInvalidArguments) {
		t.Fatalf("authorization failure misclassified as invalid arguments: %v", err)
	}
	if !strings.Contains(err.Error(), "other@example.com") {
		t.Fatalf("error does not name the organizer: %v", err)
	}
}

// TestServerDropsAttendeesWarns covers a server that rewrites ORGANIZER to the
// account and drops ATTENDEE lines on a write: the result must say plainly
// that the attendees were dropped and no invitation went out, on create and on
// update, instead of claiming success.
func TestServerDropsAttendeesWarns(t *testing.T) {
	f := newFixture(t, pluginmeta.AccessFull)
	f.srv.scheduling = true
	f.srv.stripPeople = true
	approve(t, f, "ann@example.com")
	out := payload(t, mustExec(t, f, OpCreateEvent, newMeeting))
	if out["invitations"] != "NOT sent: the server dropped the attendees" {
		t.Fatalf("result: %v", out)
	}
	warning, _ := out["warning"].(string)
	if !strings.Contains(warning, "ann@example.com") {
		t.Fatalf("warning: %q", warning)
	}
	if f.mail.count() != 0 {
		t.Fatal("no mail may be sent for dropped attendees")
	}
	txt := f.objectWith("Kickoff")
	if strings.Contains(txt, "ATTENDEE") || !strings.Contains(txt, "ORGANIZER:mailto:"+testUser) {
		t.Fatalf("stored object: %s", txt)
	}
	// The same warning on an update that adds attendees.
	id := out["event"].(map[string]any)["id"].(string)
	up := payload(t, mustExec(t, f, OpUpdateEvent,
		`{"id":"`+id+`","changes":{"attendees":[{"email":"ann@example.com"}]}}`))
	if up["invitations"] != "NOT sent: the server dropped the attendees" {
		t.Fatalf("update result: %v", up)
	}
	if w, _ := up["warning"].(string); !strings.Contains(w, "ann@example.com") {
		t.Fatalf("update warning: %q", w)
	}
}

// TestAttendeesAsStringError checks that an array argument sent as a string
// holding JSON gets a message that says what to send, on create and update.
func TestAttendeesAsStringError(t *testing.T) {
	f := newFixture(t, pluginmeta.AccessFull)
	_, err := f.exec(t, OpCreateEvent,
		`{"calendar_id":"/cal/work/","title":"T","start":"2026-12-20T09:30:00","end":"2026-12-20T10:00:00","attendees":"[{\"email\":\"ann@example.com\"}]"}`)
	if !errors.Is(err, ErrInvalidArguments) || !strings.Contains(err.Error(), "attendees must be an array") {
		t.Fatalf("create error: %v", err)
	}
	_, err = f.exec(t, OpUpdateEvent,
		`{"id":"/cal/work/x.ics","changes":{"attendees":"[{\"email\":\"ann@example.com\"}]"}}`)
	if !errors.Is(err, ErrInvalidArguments) || !strings.Contains(err.Error(), "must be an array") {
		t.Fatalf("update error: %v", err)
	}
}
