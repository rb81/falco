// This file connects the owner's "test and save" file-account flow to the files adapter.
package app

import (
	"context"

	"falco/internal/files"
	"falco/internal/web"
)

// fileConnector tries typed settings and turns a saved account into a working connection.
type fileConnector struct {
	client  *files.Client
	targets *files.TargetApprovals
	reload  func(context.Context)
}

var _ web.FileConnector = (*fileConnector)(nil)

// Test tries settings against the server without saving anything.
func (c *fileConnector) Test(ctx context.Context, in files.ConnectionTest) error {
	if c == nil || c.client == nil {
		return files.ErrUnsupported
	}
	return c.client.TestConnection(ctx, in)
}

// Connect records the connection for a saved account and refreshes the agent's file tools.
func (c *fileConnector) Connect(ctx context.Context, instanceID, identity string) error {
	if c == nil || c.targets == nil {
		return files.ErrUnsupported
	}
	if identity != "" {
		// A freshly confirmed fingerprint replaces any older one saved for a previous server address.
		if err := c.targets.ClearPeerIdentity(ctx, instanceID); err != nil {
			return err
		}
	}
	if err := c.targets.ConnectTarget(ctx, instanceID, identity); err != nil {
		return err
	}
	if c.reload != nil {
		c.reload(ctx)
	}
	return nil
}

// ForgetIdentity drops a saved server fingerprint because the server address changed.
func (c *fileConnector) ForgetIdentity(ctx context.Context, instanceID string) error {
	if c == nil || c.targets == nil {
		return files.ErrUnsupported
	}
	return c.targets.ClearPeerIdentity(ctx, instanceID)
}
