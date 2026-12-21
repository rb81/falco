// This file reports current file tools and performs bounded, non-mutating backend checks.
package files

import (
	"context"
	"encoding/json"
	"errors"
	"time"
	"unicode/utf8"

	"falco/internal/plugins"
	"falco/internal/toolpolicy"
)

// ErrUnsupported means a registered backend cannot provide a non-mutating connection check.
var ErrUnsupported = errors.New("files: non-mutating connection check is unsupported")

// ErrCheckSuperseded means a newer check or authorization change invalidated this check's result.
var ErrCheckSuperseded = errors.New("files: connection check was superseded")

// ConnectionChecker checks host-owned storage without provisioning a file-account root.
type ConnectionChecker interface {
	Check(context.Context, string) error
}

// AuthorizedTools returns only tools callable with the account's current access, grant and exact approval.
func (c *Client) AuthorizedTools(ctx context.Context, instanceID string) ([]toolpolicy.Tool, error) {
	if c == nil || c.plugins == nil || c.policy == nil || ctx == nil {
		return nil, ErrDisabled
	}
	release, err := c.plugins.AcquireAuthorizationLease(ctx, instanceID)
	if err != nil {
		return nil, err
	}
	defer release()
	inst, err := c.instance(ctx, instanceID)
	if err != nil {
		return nil, err
	}
	authorized := make([]toolpolicy.Tool, 0)
	if !inst.Enabled || inst.ApprovedDigest != inst.PluginDigest {
		return authorized, nil
	}
	if c.backends != nil {
		plugin, err := c.plugins.GetPlugin(ctx, inst.PluginID, inst.PluginVersion)
		if err != nil {
			return nil, err
		}
		if c.backends.RequiresTargetApproval(plugin.Meta.Backend) {
			if c.targets == nil {
				return authorized, nil
			}
			if _, err := c.targets.ApprovedTarget(ctx, inst, plugin); err != nil {
				if errors.Is(err, ErrTargetUnapproved) || errors.Is(err, ErrTargetUnavailable) {
					return authorized, nil
				}
				return nil, err
			}
		}
	}
	tools, err := c.toolsForInstance(ctx, inst)
	if err != nil {
		return nil, err
	}
	for _, tool := range tools {
		if err := c.checkApproved(ctx, inst, tool); err != nil {
			if errors.Is(err, ErrToolDenied) || errors.Is(err, ErrToolChanged) {
				continue
			}
			return nil, err
		}
		authorized = append(authorized, tool)
	}
	return authorized, nil
}

// Check verifies a current, approved account through one bounded root listing or a non-provisioning storage hook.
// It records generic health under the lease but does not invoke plugin code, issue references, create files or prove that mutations will succeed.
func (c *Client) Check(ctx context.Context, instanceID string) error {
	if c == nil || c.plugins == nil || c.policy == nil || c.backends == nil || ctx == nil {
		return ErrUnsupported
	}
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	// The deadline covers every step, so an expired deadline is reported as such even when an earlier step returned a different error.
	if err := c.check(ctx, instanceID); err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return context.DeadlineExceeded
		}
		return err
	}
	return nil
}

// check runs the bounded checks for Check. The caller owns the deadline.
func (c *Client) check(ctx context.Context, instanceID string) (result error) {
	token, err := c.plugins.BeginHealthCheck(ctx, instanceID, Adapter)
	if err != nil {
		return err
	}
	defer func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cleanupCancel()
		if err := c.plugins.AbandonHealthCheck(cleanupCtx, instanceID, token); err != nil {
			result = errors.Join(result, ErrBackendOperation)
		}
	}()
	release, err := c.plugins.AcquireAuthorizationLease(ctx, instanceID)
	if err != nil {
		return err
	}
	defer release()
	inst, err := c.instance(ctx, instanceID)
	if err != nil {
		return err
	}
	checked := false
	defer func() {
		if !checked || errors.Is(result, ErrUnsupported) || errors.Is(result, context.Canceled) ||
			errors.Is(result, context.DeadlineExceeded) {
			return
		}
		state, detail := "ok", "The basic file check passed."
		if result != nil {
			state, detail = "error", "The basic file check failed."
		}
		stored, err := c.plugins.FinishHealthCheck(ctx, inst.ID, token, state, detail)
		if err != nil {
			result = errors.Join(result, ErrBackendOperation)
		} else if !stored {
			result = errors.Join(result, ErrCheckSuperseded)
		}
	}()
	plugin, err := c.plugins.GetPlugin(ctx, inst.PluginID, inst.PluginVersion)
	if err != nil {
		return err
	}
	if !c.backends.supports(plugin.Meta.Backend, OpListFiles) {
		return ErrUnsupported
	}
	tools, err := Tools(inst.ID, inst.Name, inst.Access)
	if err != nil {
		return err
	}
	var tool toolpolicy.Tool
	for _, candidate := range tools {
		if candidate.Name == OpListFiles {
			tool = candidate
			break
		}
	}
	args := []byte(`{"limit":1}`)
	if _, err := c.AuthorizeRequest(ctx, tool, args); err != nil {
		return err
	}
	var target *TargetApproval
	if c.backends.RequiresTargetApproval(plugin.Meta.Backend) {
		approval, err := c.targets.CurrentApproval(ctx, inst.ID)
		if err != nil {
			return ErrTargetUnapproved
		}
		target = &approval
	}
	call, settings, err := c.plugins.RuntimeConfig(ctx, inst.ID)
	if err != nil {
		if errors.Is(err, plugins.ErrUnapproved) {
			return ErrDisabled
		}
		return ErrBackendUnavailable
	}
	backend, err := c.backends.Resolve(ctx, plugin.Meta.Backend, BackendConfig{
		InstanceID: inst.ID, PluginDigest: plugin.Digest, Settings: settings,
		Secrets: call.Secrets, TargetApproval: target,
	})
	if err != nil {
		return ErrBackendUnavailable
	}
	if scoped, ok := backend.(CallScopedBackend); ok {
		defer scoped.Close()
	}
	checked = true
	if checker, ok := backend.(ConnectionChecker); ok {
		if err := checker.Check(ctx, inst.ID); err != nil {
			return err
		}
		if _, err := c.AuthorizeRequest(ctx, tool, args); err != nil {
			return err
		}
		return ctx.Err()
	}
	raw, err := backend.Execute(ctx, BackendRequest{
		InstanceID: inst.ID, Operation: OpListFiles, Arguments: json.RawMessage(args),
	})
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		if IsPeerFailure(err) {
			return err
		}
		return ErrBackendOperation
	}
	if _, err := c.AuthorizeRequest(ctx, tool, args); err != nil {
		return err
	}
	if len(raw) == 0 || len(raw) > MaxPluginReplyBytes || !utf8.Valid(raw) {
		return ErrMalformedOutput
	}
	_, _, err = decodeListOutput(raw, 1)
	return err
}
