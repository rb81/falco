// This file routes worker tool calls to the adapter that owns the tool's
// instance. Tools do not say which adapter they belong to; the plugin of the
// instance does.
package app

import (
	"context"
	"errors"
	"falco/internal/records"
	"fmt"

	"falco/internal/plugins"
	"falco/internal/tooldispatch"
	"falco/internal/toolpolicy"
)

// routedExecutor sends each tool call to the MCP, calendar or channel adapter, chosen
// by the adapter of the plugin the tool's instance runs.
type routedExecutor struct {
	plugins  *plugins.Store
	mcp      tooldispatch.Executor
	calendar tooldispatch.Executor
	channel  tooldispatch.Executor
	// workspaceOf names the workspace of the conversation a worker serves;
	// plugin records written during the call belong to it. May be nil.
	workspaceOf func(ctx context.Context, workerID string) string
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
	if r.workspaceOf != nil {
		ctx = records.WithWorkspace(ctx, r.workspaceOf(ctx, workerID))
	}
	switch p.Adapter {
	case "mcp":
		return r.mcp.Execute(ctx, workerID, tool, args)
	case "calendar":
		return r.calendar.Execute(ctx, workerID, tool, args)
	case "channel":
		return r.channel.Execute(ctx, workerID, tool, args)
	}
	return "", errors.Join(tooldispatch.ErrDenied, fmt.Errorf("no executor for adapter %q", p.Adapter))
}
