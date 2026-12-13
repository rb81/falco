// This file seeds the first-party Exa search server as a built-in MCP instance.
package mcpclient

import (
	"context"
	"errors"

	"falco/internal/bundled"
	"falco/internal/plugins"
)

const (
	// ExaInstanceID is the fixed id of the built-in Exa instance.
	ExaInstanceID = "exa"
	// ExaURL is the Exa MCP endpoint. Keyless use returns only the free search tools.
	ExaURL = "https://mcp.exa.ai/mcp"
)

// RecommendedExaTools are the read-only search and fetch tools a UI may offer
// as one-click suggestions. They are never approved automatically. Exa's agent
// tools (agent_run, agent_run_status) are billable and stay denied unless the
// user explicitly approves them.
var RecommendedExaTools = []string{"web_search_exa", "web_fetch_exa"}

// SeedExa installs the bundled mcp plugin and creates the Exa instance if it is
// missing. It is safe to call at every startup: an existing instance, with the
// user's toggle and API key, is left untouched. It approves no tools.
func SeedExa(ctx context.Context, store *plugins.Store) error {
	p, err := store.InstallBuiltIn(ctx, bundled.MCP)
	if err != nil {
		return err
	}
	if _, err := store.GetInstance(ctx, ExaInstanceID); err == nil {
		return nil
	} else if !errors.Is(err, plugins.ErrNotFound) {
		return err
	}
	_, err = store.CreateInstance(ctx, plugins.CreateInstanceInput{
		ID: ExaInstanceID, PluginID: p.ID, PluginVersion: p.Version, Name: "Exa",
		Enabled: true, Deletable: false,
		Settings:           map[string]any{"server_url": ExaURL},
		ApprovePermissions: true,
	})
	if errors.Is(err, plugins.ErrConflict) {
		return nil
	}
	return err
}
