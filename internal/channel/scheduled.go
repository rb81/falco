// This file projects scheduled sends from timer and message records.
package channel

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"falco/internal/contacts"
	"falco/internal/timers"
)

// ScheduledRecipient includes the current trust state of an address.
type ScheduledRecipient struct {
	Recipient
	ContactStatus string `json:"contact_status"`
}

// ScheduledMessage summarizes a recorded occurrence without exposing provider output.
type ScheduledMessage struct {
	ID     int64  `json:"id"`
	RunAt  string `json:"run_at"`
	Status string `json:"status"`
}

// ScheduledView shows the exact stored payload and derived delivery state.
type ScheduledView struct {
	Account     string               `json:"account"`
	Recipients  []ScheduledRecipient `json:"recipients"`
	Subject     string               `json:"subject"`
	Body        string               `json:"body"`
	Attachments []SendFile           `json:"attachments,omitempty"`
	ReplyTo     int64                `json:"reply_to,omitempty"`
	State       string               `json:"state"`
	Reason      string               `json:"reason,omitempty"`
	Message     *ScheduledMessage    `json:"message,omitempty"`
	Latest      *ScheduledMessage    `json:"latest,omitempty"`
	CanEdit     bool                 `json:"can_edit"`
	CanCancel   bool                 `json:"can_cancel"`
}

// ProjectTimer derives the current state without treating previous repeats as this occurrence.
func (c *Client) ProjectTimer(ctx context.Context, timer timers.Timer) (ScheduledView, error) {
	inst, p, err := c.instance(ctx, timer.InstanceID)
	if err != nil {
		return ScheduledView{}, err
	}
	if timer.Operation != OpSend {
		return ScheduledView{}, ErrNotChannel
	}
	var message struct {
		Recipients  []Recipient `json:"recipients"`
		Subject     string      `json:"subject"`
		Body        string      `json:"body"`
		Attachments []SendFile  `json:"attachments"`
		ReplyTo     int64       `json:"in_reply_to"`
	}
	if err := json.Unmarshal(unwrapArrayStrings(timer.Args, "recipients", "attachments"), &message); err != nil {
		return ScheduledView{}, err
	}
	view := ScheduledView{Account: inst.Name, Subject: message.Subject, Body: message.Body,
		Attachments: message.Attachments, ReplyTo: message.ReplyTo, State: timer.Status, Recipients: []ScheduledRecipient{}}
	if message.ReplyTo > 0 && message.Subject == "" {
		reply := Message{InstanceID: inst.ID, ReplyTo: message.ReplyTo}
		if err := c.checkReply(ctx, p, &reply); err == nil {
			view.Subject = reply.Subject
		} else {
			view.Subject = "(reply subject unavailable)"
		}
	}
	seen := map[string]bool{}
	for _, recipient := range message.Recipients {
		if recipient.IdentifierType == "" && len(p.Meta.Identifiers) > 0 {
			recipient.IdentifierType = p.Meta.Identifiers[0]
		}
		if recipient.Role == "" {
			recipient.Role = RoleTo
		}
		if normalized, err := contacts.NormalizeIdentifier(recipient.IdentifierType, recipient.Identifier); err == nil {
			recipient.Identifier = normalized
		}
		recipient.Name = contacts.CleanName(recipient.Name)
		key := recipient.IdentifierType + "\x00" + recipient.Identifier
		if seen[key] {
			continue
		}
		seen[key] = true
		status := "pending"
		detail, err := c.store.Contacts.FindDetail(ctx, recipient.IdentifierType, recipient.Identifier)
		switch {
		case err == nil:
			status = detail.Status
		case errors.Is(err, contacts.ErrNotFound):
			status = "unapproved"
		default:
			return ScheduledView{}, err
		}
		view.Recipients = append(view.Recipients, ScheduledRecipient{Recipient: recipient, ContactStatus: status})
	}
	linked, err := c.store.TimerMessage(ctx, timer.ID, timer.InstanceID, timer.RunAt)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return ScheduledView{}, err
	}
	if err == nil {
		view.Message = &ScheduledMessage{ID: linked.ID, RunAt: linked.TimerRunAt, Status: linked.Status}
		view.State = linked.Status
	}
	if timer.Status == timers.StatusUncertain && (view.Message == nil || view.Message.Status == MsgSending) {
		view.State = MsgUncertain
	}
	latest, err := c.store.LatestTimerMessage(ctx, timer.ID, timer.InstanceID)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return ScheduledView{}, err
	}
	if err == nil && (view.Message == nil || latest.ID != view.Message.ID) {
		view.Latest = &ScheduledMessage{ID: latest.ID, RunAt: latest.TimerRunAt, Status: latest.Status}
	}
	view.CanCancel = timer.Status == timers.StatusPending && view.Message == nil
	view.CanEdit = view.CanCancel && timer.EverySeconds == 0
	if timer.Status == timers.StatusRunning && view.Message == nil {
		view.State = "sending"
	}
	switch view.State {
	case MsgHeld:
		view.Reason = "The message is held for contact approval. Releasing it sends now."
	case MsgFailed:
		view.Reason = "The send failed. Check account, contact and attachment conditions before creating a new schedule."
	case MsgUncertain:
		view.Reason = "Delivery may have happened. Check before creating another send."
	case timers.StatusMissed:
		view.Reason = "The scheduled time was missed; the message was not sent."
	case MsgSending:
		view.Reason = "The send is in progress and cannot be cancelled."
	}
	if view.State == "" {
		return ScheduledView{}, fmt.Errorf("invalid scheduled state")
	}
	return view, nil
}
