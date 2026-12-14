// This file connects the core guardian service to the rest of the app: it
// finds the model the user chose for the "guardian" role, and it turns a
// message that arrived through a channel into a new chat that tells the agent
// about it. The notice carries only an id and an address, never message text.
package app

import (
	"context"
	"errors"
	"fmt"

	"falco/internal/appconfig"
	"falco/internal/guardian"
	"falco/internal/inbox"
	"falco/internal/inference"
)

// guardianSource looks up the guardian model each time it is asked, so a
// change in Settings applies at once. The resolver is set after start-up
// wiring, which is why it is a field and not a constructor argument.
type guardianSource struct {
	config   *appconfig.Store
	resolver *inference.Resolver
}

// Guardian returns the model chosen for the guardian role. It returns
// guardian.ErrNotConfigured when the user has not chosen one.
func (g *guardianSource) Guardian(ctx context.Context) (guardian.Model, appconfig.RoleModel, error) {
	role, err := g.config.GetRole(ctx, appconfig.RoleGuardian)
	if errors.Is(err, appconfig.ErrNotFound) {
		return nil, appconfig.RoleModel{}, guardian.ErrNotConfigured
	}
	if err != nil {
		return nil, appconfig.RoleModel{}, err
	}
	if g.resolver == nil {
		return nil, appconfig.RoleModel{}, guardian.ErrNotConfigured
	}
	client, err := g.resolver.Client(role.InstanceID)
	if err != nil {
		return nil, appconfig.RoleModel{}, fmt.Errorf("guardian model: %w", err)
	}
	return client, role, nil
}

// notifyInbound opens a new chat holding the notice and wakes the agent to
// handle it. The waker is read at call time because it is created later.
func (a *App) notifyInbound(ctx context.Context, text string) error {
	id, err := inbox.CreateConversation(ctx, a.db)
	if err != nil {
		return err
	}
	if _, err := inbox.Send(ctx, a.db, inbox.Conversation(id), text); err != nil {
		return err
	}
	if a.Waker != nil {
		a.Waker.Wake(id)
	}
	return nil
}
