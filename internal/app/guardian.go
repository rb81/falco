// This file connects the core guardian service to the rest of the app: it
// finds the model the user chose for the "guardian" role, which judges
// material that arrives through a channel against the plugin's policy.
package app

import (
	"context"
	"errors"
	"fmt"

	"falco/internal/appconfig"
	"falco/internal/guardian"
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
