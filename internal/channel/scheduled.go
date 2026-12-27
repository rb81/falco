// This file projects scheduled sends from timer and message records.
package channel

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"falco/internal/contacts"
	"falco/internal/plugins"
	"falco/internal/timers"
)

// TimerFailure classifies trusted adapter errors without inspecting their text.
func (c *Client) TimerFailure(err error) timers.FailureReason {
	switch {
	case errors.Is(err, ErrUncertain), errors.Is(err, ErrTimeout):
		return timers.FailureUncertain
	case errors.Is(err, ErrFileChanged):
		return timers.FailureAttachmentChange
	case errors.Is(err, ErrFileLimit):
		return timers.FailureAttachmentLimit
	case errors.Is(err, ErrFileUnavailable):
		return timers.FailureAttachment
	case errors.Is(err, ErrFileUnsupported):
		return timers.FailureAttachmentUnsupported
	case errors.Is(err, ErrBlocked):
		return timers.FailureRecipient
	case errors.Is(err, ErrDisabled), errors.Is(err, ErrAuth), errors.Is(err, plugins.ErrNotFound):
		return timers.FailureAccount
	case errors.Is(err, ErrToolDenied), errors.Is(err, ErrToolChanged), errors.Is(err, ErrUnsupported):
		return timers.FailureApproval
	case errors.Is(err, ErrRejected):
		return timers.FailureRejected
	default:
		return timers.FailureUnknown
	}
}

// scheduledFailure describes only the bounded reason stored by the timer.
func scheduledFailure(reason timers.FailureReason) string {
	switch timers.SafeFailureReason(reason) {
	case timers.FailureAccount:
		return "The account is disabled or unavailable. Check its settings before creating a new schedule."
	case timers.FailureApproval:
		return "Account access, tool approval or capabilities changed. Review settings before creating a new schedule."
	case timers.FailureRecipient:
		return "A recipient is blocked or no longer approved. Review Contacts before creating a new schedule."
	case timers.FailureAttachment:
		return "An attachment is unavailable. Check the original file before creating a new schedule."
	case timers.FailureAttachmentChange:
		return "An attachment changed. Review the current file before creating a new schedule."
	case timers.FailureAttachmentUnsupported:
		return "This account no longer supports attachments. Review its capabilities before creating a new schedule."
	case timers.FailureAttachmentLimit:
		return "An attachment exceeds the supported limit. Review the files before creating a new schedule."
	case timers.FailureRejected:
		return "The provider rejected the message or a recipient. Check the account and recipient before creating a new schedule."
	default:
		return "The send failed. Check account, contact and attachment conditions before creating a new schedule."
	}
}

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

// TracksTimerOutcome identifies the fixed operation with message delivery states.
func (c *Client) TracksTimerOutcome(operation string) bool {
	return operation == OpSend
}

// TimerOutcome reads the adapter-owned message state for the claimed occurrence.
func (c *Client) TimerOutcome(ctx context.Context, instanceID string, occurrence timers.Occurrence) (timers.Outcome, error) {
	m, err := c.store.TimerMessage(ctx, occurrence.ID, instanceID, occurrence.RunAt)
	if err != nil {
		return timers.Outcome{}, err
	}
	switch m.Status {
	case MsgHeld, MsgSent, MsgFailed, MsgUncertain:
		return timers.Outcome{State: timers.OutcomeState(m.Status), MessageID: m.ID}, nil
	default:
		return timers.Outcome{}, ErrUncertain
	}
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
	if timer.Status == timers.StatusUncertain {
		view.State = MsgUncertain
	}
	latest, err := c.store.LatestTimerMessage(ctx, timer.ID, timer.InstanceID)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return ScheduledView{}, err
	}
	if err == nil && (view.Message == nil || latest.ID != view.Message.ID) {
		view.Latest = &ScheduledMessage{ID: latest.ID, RunAt: latest.TimerRunAt, Status: latest.Status}
	}
	view.CanCancel = (timer.Status == timers.StatusPending || timer.Status == timers.StatusReview) && view.Message == nil
	// Editing replaces the timer, which the service only allows while pending.
	view.CanEdit = timer.Status == timers.StatusPending && view.CanCancel && timer.EverySeconds == 0
	if timer.Status == timers.StatusRunning && view.Message == nil {
		view.State = "sending"
	}
	switch view.State {
	case MsgHeld:
		view.Reason = "The message is held for contact approval. Releasing it sends now."
	case MsgFailed:
		view.Reason = scheduledFailure(timers.FailureReason(timer.Detail))
	case MsgUncertain:
		view.Reason = "Delivery may have happened. Check before creating another send."
	case timers.StatusMissed:
		view.Reason = "The scheduled time was missed; the message was not sent."
	case timers.StatusReview:
		view.Reason = "It came due while Falco could not run it; the agent decides whether to send it or discard it."
	case MsgSending:
		view.Reason = "The send is in progress and cannot be cancelled."
	}
	if view.State == "" {
		return ScheduledView{}, fmt.Errorf("invalid scheduled state")
	}
	return view, nil
}
