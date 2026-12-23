// This file holds the rules for calendar invitations. When the agent creates,
// changes or deletes an event that has attendees, the adapter checks that
// invitations are allowed, finds a way to send them (the calendar server
// first, otherwise the chosen mail account), and checks every attendee against
// the contact book: a blocked address stops the action, an address the user
// has not approved yet holds it until they do. A held action then runs by
// itself, once, when the last attendee is approved.
package calendar

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"falco/internal/contacts"
	"falco/internal/plugins"
)

// Internal plugin operations. They are not agent tools.
const (
	opScheduling    = "scheduling"
	opInvitationICS = "invitation_ics"
)

// Errors for the invitation rules. Their text is shown to the agent.
var (
	// ErrInvitesOff means the calendar's invitation switch is off.
	ErrInvitesOff = errors.New("calendar: invitations are turned off for this calendar; ask the user to turn on \"Invite attendees\" in its settings")
	// ErrNoInviteRoute means nothing can send invitations for this calendar.
	ErrNoInviteRoute = errors.New("calendar: this calendar's server does not send invitations and no email account is set up to send them; ask the user to choose one in the calendar's settings")
	// ErrContactBlocked means an attendee is a blocked contact.
	ErrContactBlocked = errors.New("calendar: action blocked, an attendee is a blocked contact and can never be invited")
)

// Mailer sends invitation emails. The app connects it to the mail adapter; the
// calendar never imports it, so the two adapters stay apart.
type Mailer interface {
	// SenderAddress returns the address an account sends from, or an error
	// when the account cannot send calendar invitations.
	SenderAddress(ctx context.Context, instanceID string) (string, error)
	// SendInvitation mails an invitation or cancellation once per Key.
	SendInvitation(ctx context.Context, instanceID string, m Invitation) error
}

// Invitation is one calendar email: Method is REQUEST or CANCEL and ICS the
// calendar text that goes with it.
type Invitation struct {
	Recipients []Attendee
	Subject    string
	Body       string
	Method     string
	ICS        string
	Key        string
}

// route says how invitations leave for one calendar.
type route struct {
	// serverSends is true when the calendar server itself sends them.
	serverSends bool
	// organizer is the address named as organizer in the event.
	organizer string
	// mailID is the mail account used when the server does not send.
	mailID string
}

// active reports whether a route carries the invitation gate's findings: the
// server sends the invitations itself, or a mail account was chosen.
func (r route) active() bool {
	return r.serverSends || r.organizer != ""
}

// stillHeld reports that an action must keep waiting for approvals.
type stillHeld struct{ waiting []string }

func (e *stillHeld) Error() string {
	return "waiting for approval of " + strings.Join(e.waiting, ", ")
}

// probe asks the plugin whether the server sends invitations and stores the answer.
func (c *Client) probe(ctx context.Context, inst plugins.Instance) (bool, string, error) {
	var out struct {
		Sends     bool   `json:"sends"`
		Organizer string `json:"organizer"`
	}
	err := c.call(ctx, inst, opScheduling, map[string]any{}, &out)
	if errors.Is(err, ErrUnsupported) {
		out.Sends, out.Organizer, err = false, "", nil
	}
	if err != nil {
		return false, "", err
	}
	org, oerr := contacts.NormalizeIdentifier("email", out.Organizer)
	if oerr != nil {
		// An empty organizer is acceptable when the server sends invitations
		// itself (it enforces ownership); only a malformed non-empty address
		// voids the answer.
		if out.Organizer != "" {
			org, out.Sends = "", false
		} else {
			org = ""
		}
	}
	return out.Sends, org, c.saveProbe(ctx, inst.ID, out.Sends, org)
}

// Probe re-checks scheduling support for a calendar and returns the settings.
func (c *Client) Probe(ctx context.Context, instanceID string) (Settings, error) {
	inst, err := c.instance(ctx, instanceID)
	if err != nil {
		return Settings{}, err
	}
	if _, _, err := c.probe(ctx, inst); err != nil {
		return Settings{}, err
	}
	return c.Settings(ctx, instanceID)
}

// findRoute decides how invitations are sent: the server when it can,
// otherwise the chosen mail account.
func (c *Client) findRoute(ctx context.Context, inst plugins.Instance, st Settings) (route, error) {
	if st.ServerSends == SendsUnknown {
		if _, _, err := c.probe(ctx, inst); err != nil {
			return route{}, err
		}
		var err error
		if st, err = c.Settings(ctx, inst.ID); err != nil {
			return route{}, err
		}
	}
	if st.ServerSends == SendsYes {
		if st.Organizer == "" {
			// The server sends the invitations itself, so the user's own
			// address is not needed to route them. Look once more in case
			// the server can name it, but an empty answer is acceptable: the
			// server enforces organizer-only attendee changes itself.
			if _, _, err := c.probe(ctx, inst); err == nil {
				if st2, err := c.Settings(ctx, inst.ID); err == nil {
					st = st2
				}
			}
		}
		return route{serverSends: true, organizer: st.Organizer}, nil
	}
	if st.MailInstanceID == "" || c.opts.Mailer == nil {
		return route{}, ErrNoInviteRoute
	}
	addr, err := c.opts.Mailer.SenderAddress(ctx, st.MailInstanceID)
	if err != nil {
		return route{}, fmt.Errorf("%w (the chosen account is not usable: %v)", ErrNoInviteRoute, boundedDetail(err.Error()))
	}
	return route{organizer: addr, mailID: st.MailInstanceID}, nil
}

// ownsEvent tells whether the user is the organizer of an event. Only the
// organizer sends invitations; an event someone else invited the user to is
// left to the server and is not gated. When the address the server uses for
// the user is not known yet (or was never found), the check looks again
// before deciding, so a server that names the account only at its root, or a
// settings change, does not orphan events the integration itself created.
func (c *Client) ownsEvent(ctx context.Context, inst plugins.Instance, st Settings, ev Event) bool {
	if st.ServerSends == SendsUnknown || st.Organizer == "" {
		if _, _, err := c.probe(ctx, inst); err == nil {
			st, _ = c.Settings(ctx, inst.ID)
		}
	}
	if ev.Organizer == "" {
		// The reply names no organizer, so the comparisons below cannot
		// verify ownership. A server that sends the invitations itself is
		// trusted as the authority (it enforces organizer-only attendee
		// changes); otherwise the event counts as the user's own only when
		// the integration verifiably created it. On the mail route Falco
		// would otherwise mail the attendee list of a meeting it cannot
		// verify the user organizes.
		if st.ServerSends == SendsYes {
			return true
		}
		return c.wasCreated(ctx, inst.ID, ev.ID)
	}
	if st.ServerSends == SendsYes && st.Organizer == "" {
		// The server sends invitations itself and rejects attendee changes on
		// events the account does not organize, so when no address of the
		// user's own is known, the server is trusted as the authority.
		return true
	}
	if ev.Organizer == st.Organizer {
		return true
	}
	if st.MailInstanceID != "" && c.opts.Mailer != nil {
		if addr, err := c.opts.Mailer.SenderAddress(ctx, st.MailInstanceID); err == nil && addr == ev.Organizer {
			return true
		}
	}
	return false
}

// markCreated records that the integration created an event, so the ownership
// check can verify it later even when the server stores no ORGANIZER for it.
func (c *Client) markCreated(ctx context.Context, instanceID, eventID string) {
	if c.opts.DB == nil || eventID == "" {
		return
	}
	_, _ = c.opts.DB.ExecContext(ctx, `INSERT INTO calendar_created_events(instance_id, event_id, created_at) VALUES (?, ?, ?)
		ON CONFLICT(instance_id, event_id) DO NOTHING`, instanceID, eventID, nowText(time.Now()))
}

// wasCreated reports whether the integration created the event (recorded when
// it was created). It is the proof of ownership for an event whose server
// reply names no ORGANIZER.
func (c *Client) wasCreated(ctx context.Context, instanceID, eventID string) bool {
	if c.opts.DB == nil {
		return false
	}
	var one int
	err := c.opts.DB.QueryRowContext(ctx, `SELECT 1 FROM calendar_created_events WHERE instance_id = ? AND event_id = ?`,
		instanceID, eventID).Scan(&one)
	return err == nil
}

// forgetCreated drops the creation mark of an event, so a server that reuses
// a deleted event's id does not inherit its ownership.
func (c *Client) forgetCreated(ctx context.Context, instanceID, eventID string) {
	if c.opts.DB == nil {
		return
	}
	_, _ = c.opts.DB.ExecContext(ctx, `DELETE FROM calendar_created_events WHERE instance_id = ? AND event_id = ?`, instanceID, eventID)
}

// gate checks attendees against the contact book. It returns the addresses
// still waiting for approval, or ErrContactBlocked when any is blocked. With
// touch set, an unknown address is added to the book as pending so the user
// sees it on the Contacts page.
func (c *Client) gate(ctx context.Context, inst plugins.Instance, atts []Attendee, touch bool) ([]string, error) {
	if c.opts.Contacts == nil {
		return nil, fmt.Errorf("%w: the contact book is not available", ErrUnsupported)
	}
	var pending, blocked []string
	for _, a := range atts {
		var status string
		if touch {
			d, _, err := c.opts.Contacts.Touch(ctx, inst.PluginID, inst.ID, "email", a.Email, a.Name, contacts.SourceOutbound)
			if err != nil {
				return nil, err
			}
			status = d.Status
		} else {
			d, err := c.opts.Contacts.FindDetail(ctx, "email", a.Email)
			switch {
			case errors.Is(err, contacts.ErrNotFound):
				status = contacts.Pending
			case err != nil:
				return nil, err
			default:
				status = d.Status
			}
		}
		switch status {
		case contacts.Blocked:
			blocked = append(blocked, a.Email)
		case contacts.Approved:
		default:
			pending = append(pending, a.Email)
		}
	}
	if len(blocked) > 0 {
		return nil, fmt.Errorf("%w: %s", ErrContactBlocked, strings.Join(blocked, ", "))
	}
	return pending, nil
}

// emails lists the addresses of attendees.
func emails(atts []Attendee) []string {
	out := make([]string, len(atts))
	for i, a := range atts {
		out[i] = a.Email
	}
	return out
}

// invite applies the invitation rules to an action that involves recipients
// and runs it when allowed. heldID is non-zero when a held action is being
// released, in which case a still-pending attendee returns *stillHeld instead
// of holding the action a second time.
func (c *Client) invite(ctx context.Context, inst plugins.Instance, tool string, args []byte, key string,
	recips []Attendee, heldID int64, run func(route) (any, error)) (any, error) {
	if c.opts.DB == nil {
		return nil, fmt.Errorf("%w: invitations are not available", ErrUnsupported)
	}
	st, err := c.Settings(ctx, inst.ID)
	if err != nil {
		return nil, err
	}
	if !st.InviteEnabled {
		return nil, ErrInvitesOff
	}
	rt, err := c.findRoute(ctx, inst, st)
	if err != nil {
		return nil, err
	}
	pending, err := c.gate(ctx, inst, recips, true)
	if err != nil {
		return nil, err
	}
	if len(pending) > 0 {
		if heldID != 0 {
			return nil, &stillHeld{waiting: pending}
		}
		id, err := c.hold(ctx, inst.ID, tool, args, key, emails(recips))
		if err != nil {
			return nil, err
		}
		return map[string]any{
			"held": true, "action_id": id, "waiting_for": pending,
			"message": "Not done yet. The user must approve " + strings.Join(pending, ", ") +
				" as a contact first; the action then runs by itself and the invitations go out. Do not repeat it.",
		}, nil
	}
	return run(rt)
}

// invitationText builds the readable part of an invitation email.
func invitationText(ev Event, organizer, method string) (subject, body string) {
	when := ev.Start
	if ev.End != "" && ev.End != ev.Start {
		when += " to " + ev.End
	}
	if ev.Timezone != "" {
		when += " (" + ev.Timezone + ")"
	}
	lines := []string{"Event: " + ev.Title, "When: " + when}
	if ev.Location != "" {
		lines = append(lines, "Where: "+ev.Location)
	}
	lines = append(lines, "Organizer: "+organizer)
	if method == "CANCEL" {
		return "Cancelled: " + ev.Title, "This event has been cancelled.\n\n" + strings.Join(lines, "\n") + "\n"
	}
	if ev.Description != "" {
		lines = append(lines, "", ev.Description)
	}
	return "Invitation: " + ev.Title, "You are invited.\n\n" + strings.Join(lines, "\n") + "\n\nReply from your calendar app.\n"
}

// invitationICS asks the plugin for the calendar text of an invitation or
// cancellation built from the stored event.
func (c *Client) invitationICS(ctx context.Context, inst plugins.Instance, id, method string) (string, error) {
	var out struct {
		ICS string `json:"ics"`
	}
	if err := c.call(ctx, inst, opInvitationICS, map[string]any{"id": id, "method": method}, &out); err != nil {
		return "", err
	}
	return out.ICS, nil
}

// mailInvitation sends an invitation or cancellation by email. The key comes
// from the calendar text, so the same text is never sent twice.
func (c *Client) mailInvitation(ctx context.Context, rt route, ev Event, method, ics string, to []Attendee) error {
	sum := sha256.Sum256([]byte(method + "\n" + ics))
	subject, body := invitationText(ev, rt.organizer, method)
	return c.opts.Mailer.SendInvitation(ctx, rt.mailID, Invitation{Recipients: to, Subject: subject, Body: body,
		Method: method, ICS: ics, Key: "cal-" + hex.EncodeToString(sum[:16])})
}

// delivered describes how the invitations of an action went out, for the result.
func delivered(rt route, mailErr error) string {
	switch {
	case rt.serverSends:
		return "sent by the calendar server"
	case mailErr != nil:
		return "NOT sent: the event was saved but the email failed (" + boundedDetail(mailErr.Error()) + ")"
	}
	return "sent by email"
}

// fetchEvent reads one event live.
func (c *Client) fetchEvent(ctx context.Context, inst plugins.Instance, id string) (Event, error) {
	var out eventReply
	if err := c.call(ctx, inst, OpGetEvent, map[string]any{"id": id}, &out); err != nil {
		return Event{}, err
	}
	return cleanEvent(out.Event)
}

// Release runs held actions that were waiting for an address. The contact
// book calls it when the user approves an address. An action runs only when
// every one of its attendees is approved now.
func (c *Client) Release(ctx context.Context, identifier string) {
	if c.opts.DB == nil {
		return
	}
	held, err := c.heldActions(ctx)
	if err != nil {
		return
	}
	for _, a := range held {
		if identifier == "" || containsString(a.Attendees, identifier) {
			c.runHeld(ctx, a)
		}
	}
}

// containsString reports whether list holds s.
func containsString(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// runHeld claims one held action and runs it if its attendees are all
// approved. It records the outcome and tells the agent through the change log.
func (c *Client) runHeld(ctx context.Context, a Action) {
	atts := make([]Attendee, len(a.Attendees))
	for i, e := range a.Attendees {
		atts[i] = Attendee{Email: e}
	}
	pending, err := c.gate(ctx, plugins.Instance{}, atts, false)
	if err != nil {
		if ok, _ := c.claim(ctx, a.ID); ok {
			c.settle(ctx, a, nil, err)
		}
		return
	}
	if len(pending) > 0 {
		return
	}
	ok, err := c.claim(ctx, a.ID)
	if err != nil || !ok {
		return
	}
	inst, err := c.instance(ctx, a.InstanceID)
	if err == nil && !inst.Enabled {
		err = ErrDisabled
	}
	if err == nil {
		// Re-check the stored tool approval like Execute does on a direct
		// call: the user approving the held action approves that one action,
		// but a revoked approval or lowered level still stops it.
		err = c.checkCurrentApproved(ctx, inst, a.Tool)
	}
	var res any
	if err == nil {
		res, err = c.dispatch(ctx, inst, a.Tool, []byte(a.Args), a.ID)
	}
	c.settle(ctx, a, res, err)
}

// settle records how a claimed action ended: its state, and a change entry
// the agent can read with list_changes.
func (c *Client) settle(ctx context.Context, a Action, res any, err error) {
	state, detail := StateDone, "done"
	var held *stillHeld
	switch {
	case err == nil:
		if m, ok := res.(map[string]any); ok {
			if s, ok := m["invitations"].(string); ok {
				detail = "invitations " + s
				if strings.HasPrefix(s, "NOT sent") {
					state = StateFailed
				}
			}
		}
	case errors.As(err, &held):
		_, _ = c.opts.DB.ExecContext(ctx, `UPDATE calendar_actions SET state = 'held', updated_at = ? WHERE id = ? AND state = 'running'`, nowText(time.Now()), a.ID)
		return
	case errors.Is(err, ErrContactBlocked), errors.Is(err, ErrInvitesOff), errors.Is(err, ErrNoInviteRoute),
		errors.Is(err, ErrToolDenied), errors.Is(err, ErrDisabled), errors.Is(err, ErrNotOrganizer):
		state, detail = StateBlocked, err.Error()
	case errors.Is(err, ErrNotFound), errors.Is(err, ErrConflict):
		state, detail = StateStale, "the event changed or is gone: "+err.Error()
	case errors.Is(err, ErrTimeout):
		state, detail = StateUncertain, "no answer in time; check the calendar before trying again"
	default:
		state, detail = StateFailed, err.Error()
	}
	_ = c.finish(ctx, a.ID, state, detail)
	_ = c.recordChange(ctx, a.InstanceID, "action_"+state, a.EventKey, a.Summary, detail)
}

// recordChange adds one entry to the change log.
func (c *Client) recordChange(ctx context.Context, instanceID, kind, eventID, title, detail string) error {
	_, err := c.opts.DB.ExecContext(ctx, `INSERT INTO calendar_changes(instance_id, kind, event_id, title, detail, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
		instanceID, kind, eventID, boundedDetail(title), boundedDetail(detail), nowText(time.Now()))
	return err
}
