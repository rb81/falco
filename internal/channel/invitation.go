// This file lets the core send a calendar invitation as an email. It is the
// one structured send the calendar needs: an ordinary message plus a
// text/calendar part (RFC 6047). The agent has no tool for it; only the core
// calls it, after the calendar has done its own checks. The channel still
// repeats the checks that protect recipients: access level, plugin approval,
// the contact book (a blocked or unapproved address is never mailed) and the
// message log with its idempotency key.
package channel

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"falco/internal/contacts"
	"falco/internal/pluginmeta"
	"falco/internal/plugins"
)

// MaxInvitationICS bounds the calendar text of one invitation.
const MaxInvitationICS = 64 << 10

// Invitation methods (RFC 5546) the core may send.
const (
	MethodRequest = "REQUEST"
	MethodCancel  = "CANCEL"
)

// Errors specific to invitation mail.
var (
	// ErrNoInvitations means the account cannot send calendar invitations.
	ErrNoInvitations = errors.New("channel: this account cannot send calendar invitations")
	// ErrPendingContact means a recipient is not an approved contact yet.
	ErrPendingContact = errors.New("channel: a recipient is not an approved contact")
)

// InvitationMail is one invitation or cancellation to send as email.
type InvitationMail struct {
	Recipients []Recipient
	Subject    string
	Body       string
	// Method is MethodRequest or MethodCancel and must match the METHOD line in ICS.
	Method string
	ICS    string
	// Key makes the send idempotent: the same key never sends twice.
	Key string
}

// InvitationSender describes an account that can send invitations.
type InvitationSender struct {
	// Address is the address the account sends from.
	Address string
}

// InvitationSender checks that an instance can send calendar invitations now
// and returns the address it sends from. The sender address comes from the
// setting the plugin declared in its metadata, never from a fixed name.
func (c *Client) InvitationSender(ctx context.Context, instanceID string) (InvitationSender, error) {
	inst, p, err := c.invitationInstance(ctx, instanceID)
	if err != nil {
		return InvitationSender{}, err
	}
	raw, _ := inst.Settings[p.Meta.SenderSetting].(string)
	addr, err := contacts.NormalizeIdentifier("email", raw)
	if err != nil {
		return InvitationSender{}, fmt.Errorf("%w: the account has no valid sender address", ErrNoInvitations)
	}
	return InvitationSender{Address: addr}, nil
}

// invitationInstance loads an instance and checks it may send invitations:
// enabled, approved, at the send level, and declared capable by its plugin.
func (c *Client) invitationInstance(ctx context.Context, instanceID string) (plugins.Instance, plugins.Plugin, error) {
	inst, p, err := c.instance(ctx, instanceID)
	if err != nil {
		return inst, p, err
	}
	if !inst.Enabled {
		return inst, p, ErrDisabled
	}
	if !p.Meta.CalendarMail || p.Meta.SenderSetting == "" {
		return inst, p, ErrNoInvitations
	}
	if inst.ApprovedDigest != inst.PluginDigest || !pluginmeta.AccessAllows(Adapter, inst.Access, pluginmeta.ClassSend) {
		return inst, p, ErrToolDenied
	}
	if err := c.checkOperation(ctx, inst, p, OpSend); err != nil {
		return inst, p, err
	}
	return inst, p, nil
}

// SendInvitation mails an invitation or cancellation through an account. It
// returns the message log id. A recipient who is blocked fails with
// ErrBlocked and one who is not approved with ErrPendingContact; in both cases
// nothing is sent. An uncertain outcome is logged and never retried.
func (c *Client) SendInvitation(ctx context.Context, instanceID string, in InvitationMail) (int64, error) {
	inst, p, err := c.invitationInstance(ctx, instanceID)
	if err != nil {
		return 0, err
	}
	if err := checkInvitation(in); err != nil {
		return 0, err
	}
	m := Message{PluginID: inst.PluginID, InstanceID: inst.ID, Direction: "out", Subject: in.Subject, Body: in.Body,
		IdempotencyKey: in.Key, Status: MsgSending,
		calendar: map[string]any{"method": in.Method, "ics": in.ICS}}
	for _, r := range in.Recipients {
		id, err := contacts.NormalizeIdentifier("email", r.Identifier)
		if err != nil || !contains(p.Meta.Identifiers, "email") {
			return 0, invalid("recipient %q must be an email address", boundedDetail(r.Identifier))
		}
		ct, _, err := c.store.Contacts.Touch(ctx, inst.PluginID, inst.ID, "email", id, r.Name, contacts.SourceOutbound)
		if err != nil {
			return 0, err
		}
		switch ct.Status {
		case StatusBlocked:
			return 0, fmt.Errorf("%w: %s", ErrBlocked, id)
		case StatusApproved:
		default:
			return 0, fmt.Errorf("%w: %s", ErrPendingContact, id)
		}
		m.Recipients = append(m.Recipients, Recipient{Name: contacts.CleanName(r.Name), Identifier: id, IdentifierType: "email", Role: RoleTo})
	}
	id, err := c.store.CreateMessage(ctx, m)
	if errors.Is(err, ErrDuplicate) {
		old, gerr := c.store.MessageByKey(ctx, in.Key)
		if gerr != nil {
			return 0, gerr
		}
		return old.ID, nil
	}
	if err != nil {
		return 0, err
	}
	m.ID = id
	if _, err := c.deliver(ctx, inst, m); err != nil {
		return id, err
	}
	return id, nil
}

// checkInvitation validates the parts of an invitation mail the core controls.
func checkInvitation(in InvitationMail) error {
	if in.Method != MethodRequest && in.Method != MethodCancel {
		return invalid("method must be REQUEST or CANCEL")
	}
	if len(in.Recipients) == 0 || len(in.Recipients) > MaxRecipients {
		return invalid("give between 1 and %d recipients", MaxRecipients)
	}
	if in.Key == "" {
		return invalid("an idempotency key is required")
	}
	if err := checkText("subject", in.Subject, MaxSubject, false); err != nil {
		return err
	}
	if err := checkText("body", in.Body, MaxBody, true); err != nil {
		return err
	}
	if len(in.ICS) == 0 || len(in.ICS) > MaxInvitationICS {
		return invalid("the calendar text is empty or too large")
	}
	if err := checkText("calendar text", in.ICS, MaxInvitationICS, true); err != nil {
		return err
	}
	text := strings.ReplaceAll(in.ICS, "\r\n", "\n")
	if !strings.HasPrefix(text, "BEGIN:VCALENDAR\n") || !strings.Contains(text, "\nMETHOD:"+in.Method+"\n") {
		return invalid("the calendar text must be a VCALENDAR with METHOD:%s", in.Method)
	}
	return nil
}
