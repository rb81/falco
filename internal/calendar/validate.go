// This file validates everything that crosses the adapter boundary: tool
// arguments coming from a worker and events coming back from a calendar
// plugin. Arguments are checked strictly and rejected on any doubt. Server
// data is checked for shape (ids and times) and trimmed to size limits, so one
// odd event cannot break a whole listing.
package calendar

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"falco/internal/contacts"
)

// Size limits for event fields and listings.
const (
	MaxTitle       = 500
	MaxLocation    = 500
	MaxDescription = 8 << 10
	MaxRecurrence  = 500
	MaxListLimit   = 200
	// MaxAttendees bounds the attendees an agent may put on one event.
	MaxAttendees = 50
	// maxReportedAttendees bounds the attendees read back from a server.
	maxReportedAttendees = 100
	maxAttendeeName      = 200
	// MaxRangeDays bounds the time range of one list_events call.
	MaxRangeDays = 400
	maxHref      = 1024
	maxETag      = 256
)

var (
	// hrefRE allows only the characters of a plain URL path. Spaces, queries,
	// fragments and backslashes are rejected.
	hrefRE = regexp.MustCompile(`^/[A-Za-z0-9._~!$&'()*+,;=:@%/-]*$`)
	// zoneRE matches IANA-style zone names such as Europe/London or Etc/GMT+1.
	zoneRE = regexp.MustCompile(`^[A-Za-z0-9_+\-]+(/[A-Za-z0-9_+\-]+){0,2}$`)
	// rruleRE is a conservative shape for an iCalendar RRULE value.
	rruleRE = regexp.MustCompile(`^[A-Z]+=[A-Za-z0-9,;=+\-:]+$`)
	// etagRE allows printable ASCII without control characters.
	etagRE = regexp.MustCompile(`^[\x21-\x7e]+$`)
)

// Event is the calendar event shape shared by tools and plugins.
type Event struct {
	ID          string `json:"id,omitempty"`
	Title       string `json:"title"`
	Start       string `json:"start"`
	End         string `json:"end"`
	AllDay      bool   `json:"all_day"`
	Timezone    string `json:"timezone,omitempty"`
	Location    string `json:"location,omitempty"`
	Description string `json:"description,omitempty"`
	Recurrence  string `json:"recurrence,omitempty"`
	Status      string `json:"status,omitempty"`
	ETag        string `json:"etag,omitempty"`
	// Organizer and Attendees describe a meeting. Attendees carry the replies
	// the server holds; the agent supplies only email and name.
	Organizer string     `json:"organizer,omitempty"`
	Attendees []Attendee `json:"attendees,omitempty"`
}

// Attendee is one invited person. Role and Response come from the server and
// are ignored when the agent supplies an event.
type Attendee struct {
	Email    string `json:"email"`
	Name     string `json:"name,omitempty"`
	Role     string `json:"role,omitempty"`
	Response string `json:"response,omitempty"`
}

// Calendar is one calendar in an account.
type Calendar struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

// Changes is the partial update of an event. A nil field is left alone; an
// empty string clears an optional field.
type Changes struct {
	Title       *string `json:"title,omitempty"`
	Start       *string `json:"start,omitempty"`
	End         *string `json:"end,omitempty"`
	Timezone    *string `json:"timezone,omitempty"`
	Location    *string `json:"location,omitempty"`
	Description *string `json:"description,omitempty"`
	Recurrence  *string `json:"recurrence,omitempty"`
	Status      *string `json:"status,omitempty"`
	// Attendees replaces the whole attendee list; an empty list removes everyone.
	Attendees *[]Attendee `json:"attendees,omitempty"`
}

// decodeStrict decodes JSON into v and rejects unknown fields and trailing data.
func decodeStrict(raw []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if dec.More() {
		return fmt.Errorf("trailing data")
	}
	return nil
}

// invalid builds an ErrInvalidArguments error with a short reason.
func invalid(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidArguments, fmt.Sprintf(format, a...))
}

// argError turns a JSON decoding failure into an argument error. A common model
// slip is an array- or object-typed argument sent as a string that holds JSON,
// so that case gets a message that says what to send instead of a raw
// unmarshal error.
func argError(err error) error {
	var te *json.UnmarshalTypeError
	if errors.As(err, &te) && te.Value == "string" && te.Field != "" {
		kind := "an array"
		if te.Type != nil {
			switch te.Type.Kind() {
			case reflect.Map, reflect.Struct:
				kind = "an object"
			}
		}
		return invalid("%s must be %s, not a string holding JSON", te.Field, kind)
	}
	return invalid("%v", err)
}

// validHref reports whether s is a safe server path usable as a calendar or event id.
func validHref(s string) bool {
	if len(s) > maxHref || !hrefRE.MatchString(s) {
		return false
	}
	for _, seg := range strings.Split(s, "/") {
		if seg == ".." || seg == "." {
			return false
		}
		if !strings.Contains(seg, "%") {
			continue
		}
		// The plugin builds a server request path from the id and the server
		// decodes percent-escapes before routing it, so a segment is refused
		// when its escapes are malformed or its decoded form is a dot
		// segment or hides a path separator.
		dec, err := url.PathUnescape(seg)
		if err != nil || dec == "." || dec == ".." || strings.ContainsAny(dec, "/\\") {
			return false
		}
	}
	return true
}

// checkText validates free text: valid UTF-8, no NUL, bounded length, and
// control characters only where allowed (newlines and tabs in multi-line text).
func checkText(name, s string, max int, multiline bool) error {
	if len(s) > max {
		return invalid("%s is longer than %d bytes", name, max)
	}
	if !utf8.ValidString(s) {
		return invalid("%s is not valid UTF-8", name)
	}
	for _, r := range s {
		if r == '\n' || r == '\t' || r == '\r' {
			if multiline {
				continue
			}
			return invalid("%s must be a single line", name)
		}
		if r < 0x20 || r == 0x7f {
			return invalid("%s contains control characters", name)
		}
	}
	return nil
}

// parsedTime is a calendar time with its kind.
type parsedTime struct {
	t      time.Time
	allDay bool
	// zoned is true when the text carries its own UTC offset (Z or +HH:MM).
	zoned bool
}

// parseTime parses the three accepted forms: YYYY-MM-DD, YYYY-MM-DDTHH:MM:SS
// and the same with Z or an offset.
func parseTime(s string) (parsedTime, error) {
	if t, err := time.Parse("2006-01-02", s); err == nil {
		return parsedTime{t: t, allDay: true}, nil
	}
	if t, err := time.Parse("2006-01-02T15:04:05", s); err == nil {
		return parsedTime{t: t}, nil
	}
	if t, err := time.Parse("2006-01-02T15:04:05Z07:00", s); err == nil {
		return parsedTime{t: t, zoned: true}, nil
	}
	return parsedTime{}, fmt.Errorf("%q is not a valid time", boundedDetail(s))
}

// normalizeWriteTimes validates a start and end pair for a write and returns
// them in an unambiguous form: date-only values stay date-only, times that
// carry an offset stay as they are, and local times are resolved against tz
// into the same wall clock with its correct UTC offset attached. Local times
// without a zone are refused: a write never guesses a time zone, because a
// guessed zone silently stores the wrong instant.
func normalizeWriteTimes(start, end, tz string) (string, string, error) {
	s, err := parseTime(start)
	if err != nil {
		return "", "", invalid("start: %v", err)
	}
	e, err := parseTime(end)
	if err != nil {
		return "", "", invalid("end: %v", err)
	}
	if s.allDay != e.allDay {
		return "", "", invalid("start and end must both be dates or both be times")
	}
	if tz != "" && (s.allDay || s.zoned || e.zoned) {
		return "", "", invalid("timezone only applies to local times without Z or an offset")
	}
	if s.allDay {
		if !e.t.After(s.t) {
			return "", "", invalid("all-day end must be after start (end is exclusive)")
		}
		return start, end, nil
	}
	if !s.zoned {
		if tz == "" {
			return "", "", invalid("start and end must carry a UTC offset (Z or +HH:MM), be date-only, or come with the timezone parameter; a write never guesses a time zone")
		}
		if err := checkZone(tz); err != nil {
			return "", "", err
		}
		loc, err := time.LoadLocation(tz)
		if err != nil {
			return "", "", invalid("timezone %q is not a known time zone", boundedDetail(tz))
		}
		// parseTime read the local times as UTC clock fields; rebuild them as
		// wall clock in the named zone and format with that zone's offset.
		wall := func(t time.Time) time.Time {
			return time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second(), 0, loc)
		}
		s.t, e.t = wall(s.t), wall(e.t)
		start = s.t.Format("2006-01-02T15:04:05Z07:00")
		end = e.t.Format("2006-01-02T15:04:05Z07:00")
	}
	if e.t.Before(s.t) {
		return "", "", invalid("end is before start")
	}
	return start, end, nil
}

// allDayOf reports whether a validated time text is a date-only value.
func allDayOf(text string) bool {
	p, err := parseTime(text)
	return err == nil && p.allDay
}

// eventInstant resolves one event time to an instant for comparison. Times
// with an offset speak for themselves; local times are read in the event's
// timezone when it names a known zone, and otherwise as UTC, which is the
// form the plugin contract asks plugins to return.
func eventInstant(text string, allDay bool, tz string) (time.Time, error) {
	p, err := parseTime(text)
	if err != nil {
		return time.Time{}, err
	}
	if p.allDay != allDay {
		return time.Time{}, fmt.Errorf("kind mismatch")
	}
	if p.zoned || p.allDay || tz == "" {
		return p.t, nil
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return p.t, nil // unknown zone: fall back to the UTC reading
	}
	return time.Date(p.t.Year(), p.t.Month(), p.t.Day(), p.t.Hour(), p.t.Minute(), p.t.Second(), 0, loc), nil
}

// checkStoredTimes compares the times a write asked for with the times the
// stored event carries, and fails loudly when they name different moments.
// A write API that validates its own output turns a silent wrong instant
// into an error that names both times and the event, so it can be repaired.
// want carries the normalized request times; unchanged fields pass empty.
func checkStoredTimes(wantStart, wantEnd string, wantAllDay bool, got Event) error {
	pair := func(want, gotText, field string) error {
		if want == "" {
			return nil
		}
		if wantAllDay != got.AllDay {
			return fmt.Errorf("%w: the server stored %s as a different kind of time than the %s requested for event %s; inspect or delete it",
				ErrServer, field, field, got.ID)
		}
		if wantAllDay {
			if want != gotText {
				return fmt.Errorf("%w: the server stored %s %s but %s was requested for event %s; inspect or delete it",
					ErrServer, field, boundedDetail(gotText), boundedDetail(want), got.ID)
			}
			return nil
		}
		wi, werr := eventInstant(want, false, "")
		gi, gerr := eventInstant(gotText, false, got.Timezone)
		if werr != nil || gerr != nil {
			return nil // unparseable sides were already rejected upstream
		}
		if !wi.Equal(gi) {
			return fmt.Errorf("%w: the server stored %s %s but %s was requested for event %s; inspect or delete it",
				ErrServer, field, boundedDetail(gotText), boundedDetail(want), got.ID)
		}
		return nil
	}
	if err := pair(wantStart, got.Start, "start"); err != nil {
		return err
	}
	return pair(wantEnd, got.End, "end")
}

// checkZone validates an optional IANA zone name.
func checkZone(tz string) error {
	if tz != "" && (len(tz) > 64 || !zoneRE.MatchString(tz)) {
		return invalid("timezone is not a valid zone name")
	}
	return nil
}

// checkStatus validates an optional event status.
func checkStatus(s string) error {
	switch s {
	case "", "confirmed", "tentative", "cancelled":
		return nil
	}
	return invalid("status must be confirmed, tentative or cancelled")
}

// checkRecurrence validates an optional RRULE value.
func checkRecurrence(s string) error {
	if s == "" {
		return nil
	}
	if len(s) > MaxRecurrence || !rruleRE.MatchString(s) || !strings.HasPrefix(s, "FREQ=") && !strings.Contains(s, ";FREQ=") {
		return invalid("recurrence must be an RRULE value such as FREQ=WEEKLY")
	}
	return nil
}

// checkETag validates an optional etag.
func checkETag(s string) error {
	if s != "" && (len(s) > maxETag || !etagRE.MatchString(s)) {
		return invalid("etag is not valid")
	}
	return nil
}

// checkAttendees validates an attendee list given by the agent and returns it
// with normalised addresses and only email and name kept. Duplicates and
// addresses that are not plain email addresses are refused.
func checkAttendees(in []Attendee) ([]Attendee, error) {
	if len(in) > MaxAttendees {
		return nil, invalid("an event can have at most %d attendees", MaxAttendees)
	}
	seen := map[string]bool{}
	out := make([]Attendee, 0, len(in))
	for _, a := range in {
		email, err := contacts.NormalizeIdentifier("email", a.Email)
		if err != nil {
			return nil, invalid("attendee %q is not a valid email address", boundedDetail(a.Email))
		}
		if seen[email] {
			return nil, invalid("attendee %s is listed twice", email)
		}
		seen[email] = true
		if err := checkText("attendee name", a.Name, maxAttendeeName, false); err != nil {
			return nil, err
		}
		out = append(out, Attendee{Email: email, Name: a.Name})
	}
	return out, nil
}

// cleanAttendees trims the attendees a server reports: bad addresses are
// dropped, text is bounded and role and reply are limited to known words.
func cleanAttendees(in []Attendee) []Attendee {
	var out []Attendee
	for _, a := range in {
		if len(out) >= maxReportedAttendees {
			break
		}
		email, err := contacts.NormalizeIdentifier("email", a.Email)
		if err != nil {
			continue
		}
		out = append(out, Attendee{Email: email, Name: trim(a.Name, maxAttendeeName, false),
			Role:     knownWord(a.Role, "req_participant", "opt_participant", "chair", "non_participant"),
			Response: knownWord(a.Response, "needs_action", "accepted", "declined", "tentative", "delegated")})
	}
	return out
}

// knownWord returns s when it is one of the allowed words, otherwise "".
func knownWord(s string, allowed ...string) string {
	for _, w := range allowed {
		if s == w {
			return s
		}
	}
	return ""
}

// missingAttendees lists the requested attendees the stored event does not
// carry, by address. Both lists hold normalized addresses. A server that drops
// ATTENDEE lines on a write must not be reported as having sent invitations.
func missingAttendees(want, got []Attendee) []string {
	have := map[string]bool{}
	for _, a := range got {
		have[a.Email] = true
	}
	var out []string
	for _, a := range want {
		if !have[a.Email] {
			out = append(out, a.Email)
		}
	}
	return out
}

// validateNewEvent checks the fields of an event to be created.
func validateNewEvent(e Event) error {
	if strings.TrimSpace(e.Title) == "" {
		return invalid("title is required")
	}
	if err := checkText("title", e.Title, MaxTitle, false); err != nil {
		return err
	}
	if err := checkText("location", e.Location, MaxLocation, false); err != nil {
		return err
	}
	if err := checkText("description", e.Description, MaxDescription, true); err != nil {
		return err
	}
	if err := checkZone(e.Timezone); err != nil {
		return err
	}
	if err := checkRecurrence(e.Recurrence); err != nil {
		return err
	}
	if err := checkStatus(e.Status); err != nil {
		return err
	}
	_, _, err := normalizeWriteTimes(e.Start, e.End, e.Timezone)
	return err
}

// validateChanges checks a partial update. It must change something, and a
// change to the time must give both start and end.
func validateChanges(c Changes) error {
	if c == (Changes{}) {
		return invalid("changes is empty")
	}
	if c.Title != nil {
		if strings.TrimSpace(*c.Title) == "" {
			return invalid("title cannot be empty")
		}
		if err := checkText("title", *c.Title, MaxTitle, false); err != nil {
			return err
		}
	}
	if c.Location != nil {
		if err := checkText("location", *c.Location, MaxLocation, false); err != nil {
			return err
		}
	}
	if c.Description != nil {
		if err := checkText("description", *c.Description, MaxDescription, true); err != nil {
			return err
		}
	}
	if c.Timezone != nil {
		if err := checkZone(*c.Timezone); err != nil {
			return err
		}
	}
	if c.Recurrence != nil {
		if err := checkRecurrence(*c.Recurrence); err != nil {
			return err
		}
	}
	if c.Status != nil {
		if err := checkStatus(*c.Status); err != nil || *c.Status == "" {
			return invalid("status must be confirmed, tentative or cancelled")
		}
	}
	if c.Attendees != nil {
		if _, err := checkAttendees(*c.Attendees); err != nil {
			return err
		}
	}
	if (c.Start == nil) != (c.End == nil) {
		return invalid("give both start and end when changing the time")
	}
	if c.Start != nil {
		tz := ""
		if c.Timezone != nil {
			tz = *c.Timezone
		}
		_, _, err := normalizeWriteTimes(*c.Start, *c.End, tz)
		return err
	}
	if c.Timezone != nil {
		return invalid("change the timezone together with start and end")
	}
	return nil
}

// trim cuts s to at most n bytes at a character boundary and removes control
// characters (keeping newlines and tabs when multiline).
func trim(s string, n int, multiline bool) string {
	s = strings.ToValidUTF8(s, "")
	s = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' {
			if multiline {
				return r
			}
			return ' '
		}
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s)
	return cutUTF8(s, n)
}

// cutUTF8 cuts s to at most n bytes without splitting a character.
func cutUTF8(s string, n int) string {
	if n <= 0 {
		return ""
	}
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// cleanEvent validates an event returned by a plugin. The id and times must be
// well formed or the reply is rejected; text is trimmed to size limits.
func cleanEvent(e Event) (Event, error) {
	if !validHref(e.ID) {
		return Event{}, fmt.Errorf("%w: bad event id", ErrMalformed)
	}
	s, serr := parseTime(e.Start)
	en, eerr := parseTime(e.End)
	if serr != nil || eerr != nil || s.allDay != en.allDay || e.AllDay != s.allDay {
		return Event{}, fmt.Errorf("%w: bad event time", ErrMalformed)
	}
	e.Title = trim(e.Title, MaxTitle, false)
	e.Location = trim(e.Location, MaxLocation, false)
	e.Description = trim(e.Description, MaxDescription, true)
	if checkZone(e.Timezone) != nil {
		e.Timezone = ""
	}
	if checkRecurrence(e.Recurrence) != nil {
		e.Recurrence = ""
	}
	if checkStatus(e.Status) != nil {
		e.Status = ""
	}
	if checkETag(e.ETag) != nil {
		e.ETag = ""
	}
	e.Attendees = cleanAttendees(e.Attendees)
	if o, err := contacts.NormalizeIdentifier("email", e.Organizer); err == nil {
		e.Organizer = o
	} else {
		e.Organizer = ""
	}
	return e, nil
}

// cleanCalendar validates a calendar returned by a plugin.
func cleanCalendar(c Calendar) (Calendar, error) {
	if !validHref(c.ID) {
		return Calendar{}, fmt.Errorf("%w: bad calendar id", ErrMalformed)
	}
	c.Name = trim(c.Name, MaxTitle, false)
	c.Description = trim(c.Description, MaxLocation, false)
	return c, nil
}

// utcCompact converts a validated time to the compact UTC form the plugin
// interface uses for time ranges (YYYYMMDDTHHMMSSZ). Dates and local times are read as UTC; the
// range is only a filter, so a few hours of slack is harmless.
func utcCompact(s string) (string, error) {
	p, err := parseTime(s)
	if err != nil {
		return "", err
	}
	return p.t.UTC().Format("20060102T150405Z"), nil
}
