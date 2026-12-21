// This file routes worker tool calls to the adapter that owns the tool's
// instance. Tools do not say which adapter they belong to; the plugin of the
// instance does.
package app

import (
	"context"
	"errors"
	"fmt"

	"falco/internal/calendar"
	"falco/internal/channel"
	"falco/internal/plugins"
	"falco/internal/tooldispatch"
	"falco/internal/toolpolicy"
)

// routedExecutor sends each tool call to its adapter, chosen by the adapter of
// the plugin the tool's instance runs.
type routedExecutor struct {
	plugins  *plugins.Store
	mcp      tooldispatch.Executor
	calendar tooldispatch.Executor
	channel  tooldispatch.Executor
	files    tooldispatch.Executor
}

// Execute looks up the instance behind the tool and forwards the call to its
// adapter. Unknown instances and adapters are refused.
func (r *routedExecutor) Execute(ctx context.Context, workerID string, tool toolpolicy.Tool, args []byte) (string, error) {
	inst, err := r.plugins.GetInstance(ctx, tool.ServerID)
	if err != nil {
		return "", err
	}
	p, err := r.plugins.GetPlugin(ctx, inst.PluginID, inst.PluginVersion)
	if err != nil {
		return "", err
	}
	switch p.Adapter {
	case "mcp":
		return r.mcp.Execute(ctx, workerID, tool, args)
	case "calendar":
		return r.calendar.Execute(ctx, workerID, tool, args)
	case "channel":
		return r.channel.Execute(ctx, workerID, tool, args)
	case "files":
		return r.files.Execute(ctx, workerID, tool, args)
	}
	return "", errors.Join(tooldispatch.ErrDenied, fmt.Errorf("no executor for adapter %q", p.Adapter))
}

// calendarMailer lets the calendar send invitation emails through the mail
// adapter without the two adapters importing each other.
type calendarMailer struct {
	channel *channel.Client
}

// SenderAddress returns the address an account sends invitations from.
func (m *calendarMailer) SenderAddress(ctx context.Context, instanceID string) (string, error) {
	s, err := m.channel.InvitationSender(ctx, instanceID)
	if err != nil {
		return "", err
	}
	return s.Address, nil
}

// SendInvitation mails an invitation or cancellation once per key.
func (m *calendarMailer) SendInvitation(ctx context.Context, instanceID string, inv calendar.Invitation) error {
	mail := channel.InvitationMail{Subject: inv.Subject, Body: inv.Body, Method: inv.Method, ICS: inv.ICS, Key: inv.Key}
	for _, r := range inv.Recipients {
		mail.Recipients = append(mail.Recipients, channel.Recipient{Name: r.Name, Identifier: r.Email, IdentifierType: "email", Role: channel.RoleTo})
	}
	_, err := m.channel.SendInvitation(ctx, instanceID, mail)
	return err
}
