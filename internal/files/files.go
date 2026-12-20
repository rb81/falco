// Package files defines fixed file tools and routes authorized calls to
// registered, host-owned backends. Plugin code can request only the operation
// already validated by this adapter and never receives private locators.
package files

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"falco/internal/pluginrt"
	"falco/internal/plugins"
	"falco/internal/toolpolicy"
)

// Adapter is the adapter name stored in plugin metadata.
const Adapter = "files"

// Errors returned while preparing or authorizing file tools.
var (
	// ErrDisabled means the instance is disabled or its plugin digest is not approved.
	ErrDisabled = errors.New("files: instance is disabled or unapproved")
	// ErrNotFiles means the instance does not belong to the files adapter.
	ErrNotFiles = errors.New("files: instance is not a files adapter")
	// ErrToolDenied means the operation is not allowed or has no stored approval.
	ErrToolDenied = errors.New("files: operation is not allowed at this access level")
	// ErrToolChanged means the supplied tool no longer matches the adapter definition.
	ErrToolChanged = errors.New("files: operation definition changed since approval")
	// ErrInvalidArguments means the request does not match the fixed tool contract.
	ErrInvalidArguments = errors.New("files: invalid arguments")
	// ErrBackendUnavailable means the plugin selected no registered backend.
	ErrBackendUnavailable = errors.New("files: backend unavailable")
	// ErrBackendOperation means a host backend could not complete its operation.
	ErrBackendOperation = errors.New("files: backend operation failed")
	// ErrMutationUncertain means a mutation may have happened; inspect files before retrying.
	ErrMutationUncertain = errors.New("files: mutation outcome is uncertain; inspect files before retrying")
	// ErrReferenceCleanup means an uncertain mutation's old opaque reference could not be retired.
	ErrReferenceCleanup = errors.New("files: could not retire uncertain mutation reference")
	// ErrCapabilityMissing means the plugin did not use its call-scoped capability.
	ErrCapabilityMissing = errors.New("files: plugin did not execute the authorized operation")
	// ErrPluginExecution means the plugin failed while invoking the host capability.
	ErrPluginExecution = errors.New("files: plugin execution failed")
)

// Client prepares the files tool policy and revalidates it before a caller may
// invoke a future host-scoped file capability.
type Client struct {
	plugins  *plugins.Store
	policy   *toolpolicy.Store
	syncMu   sync.Mutex
	engine   pluginrt.Engine
	refs     *ReferenceStore
	backends *BackendRegistry
	targets  *TargetApprovals
	timeout  time.Duration
}

// New creates a files Client. Both stores are required.
func New(store *plugins.Store, policy *toolpolicy.Store) *Client {
	return &Client{plugins: store, policy: policy, timeout: DefaultCallTimeout}
}

// Sync records and approves precisely the tools allowed by one instance's
// access level. The level is the user's adapter-wide approval.
func (c *Client) Sync(ctx context.Context, instanceID string) error {
	if c == nil || c.plugins == nil || c.policy == nil {
		return ErrDisabled
	}
	c.syncMu.Lock()
	defer c.syncMu.Unlock()

	inst, err := c.instance(ctx, instanceID)
	if err != nil {
		return err
	}
	tools, err := c.toolsForInstance(ctx, inst)
	if err != nil {
		return err
	}
	if err := c.policy.RecordDiscovered(ctx, inst.ID, tools); err != nil {
		return err
	}
	for _, tool := range tools {
		if err := c.policy.Approve(ctx, tool); err != nil {
			return err
		}
	}
	return nil
}

// SyncAll synchronizes every files instance and reports failures together.
func (c *Client) SyncAll(ctx context.Context) error {
	if c == nil || c.plugins == nil || c.policy == nil {
		return ErrDisabled
	}
	instances, err := c.plugins.ListInstances(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, inst := range instances {
		if _, err := c.instance(ctx, inst.ID); errors.Is(err, ErrNotFiles) {
			continue
		} else if err != nil {
			errs = append(errs, fmt.Errorf("instance %q: %w", inst.ID, err))
			continue
		}
		if err := c.Sync(ctx, inst.ID); err != nil {
			errs = append(errs, fmt.Errorf("instance %q: %w", inst.ID, err))
		}
	}
	return errors.Join(errs...)
}

// Authorize verifies the current instance state, access level, exact tool
// definition and stored approval immediately before a future adapter call.
// It returns no secrets or runtime capability.
func (c *Client) Authorize(ctx context.Context, tool toolpolicy.Tool) (plugins.Instance, error) {
	if c == nil || c.plugins == nil || c.policy == nil {
		return plugins.Instance{}, ErrDisabled
	}
	inst, err := c.instance(ctx, tool.ServerID)
	if err != nil {
		return plugins.Instance{}, err
	}
	if !inst.Enabled || inst.ApprovedDigest != inst.PluginDigest {
		return plugins.Instance{}, ErrDisabled
	}
	if err := c.requireTargetApproval(ctx, inst); err != nil {
		return plugins.Instance{}, err
	}
	if err := c.checkApproved(ctx, inst, tool); err != nil {
		return plugins.Instance{}, err
	}
	return inst, nil
}

// AuthorizeRequest validates one tool request and then rechecks its current
// instance state, access level and exact stored approval.
func (c *Client) AuthorizeRequest(ctx context.Context, tool toolpolicy.Tool, args []byte) (plugins.Instance, error) {
	if err := ValidateArguments(tool.Name, args); err != nil {
		return plugins.Instance{}, err
	}
	return c.Authorize(ctx, tool)
}

// instance loads the instance and confirms its installed plugin uses this adapter.
func (c *Client) instance(ctx context.Context, instanceID string) (plugins.Instance, error) {
	inst, err := c.plugins.GetInstance(ctx, instanceID)
	if err != nil {
		return plugins.Instance{}, err
	}
	plugin, err := c.plugins.GetPlugin(ctx, inst.PluginID, inst.PluginVersion)
	if err != nil {
		return plugins.Instance{}, err
	}
	if plugin.Adapter != Adapter {
		return plugins.Instance{}, ErrNotFiles
	}
	return inst, nil
}

// checkApproved rejects tools that are stale, disallowed, or absent from policy.
func (c *Client) checkApproved(ctx context.Context, inst plugins.Instance, tool toolpolicy.Tool) error {
	expectedTools, err := c.toolsForInstance(ctx, inst)
	if err != nil {
		return err
	}
	var expected *toolpolicy.Tool
	for i := range expectedTools {
		if expectedTools[i].Name == tool.Name {
			expected = &expectedTools[i]
			break
		}
	}
	if expected == nil {
		return ErrToolDenied
	}

	if expected.Version != tool.Version || !bytes.Equal(expected.Definition, tool.Definition) {
		return ErrToolChanged
	}
	stored, err := c.policy.List(ctx, inst.ID)
	if err != nil {
		return err
	}
	for _, entry := range stored {
		if entry.Tool.Name == expected.Name && entry.Approved &&
			entry.Tool.Version == expected.Version &&
			bytes.Equal(entry.Tool.Definition, expected.Definition) {
			return nil
		}
	}
	return ErrToolDenied
}

// SetTargetApprovals connects host target approval state to tool authorization and execution.
func (c *Client) SetTargetApprovals(targets *TargetApprovals) {
	if c != nil {
		c.targets = targets
	}
}

// toolsForInstance intersects adapter access with the registered backend capabilities.
func (c *Client) toolsForInstance(ctx context.Context, inst plugins.Instance) ([]toolpolicy.Tool, error) {
	tools, err := Tools(inst.ID, inst.Name, inst.Access)
	if err != nil || c.backends == nil {
		return tools, err
	}
	plugin, err := c.plugins.GetPlugin(ctx, inst.PluginID, inst.PluginVersion)
	if err != nil {
		return nil, err
	}
	operations := c.backends.SupportedOperations(plugin.Meta.Backend)
	if operations == nil {
		return nil, nil
	}
	allowed := make(map[string]bool, len(operations))
	for _, operation := range operations {
		allowed[operation] = true
	}
	var targetApproval TargetApproval
	filtered := tools[:0]
	if c.backends.RequiresTargetApproval(plugin.Meta.Backend) {
		if c.targets == nil {
			return nil, nil
		}
		var err error
		targetApproval, err = c.targets.ApprovedTarget(ctx, inst, plugin)
		if err != nil {
			return nil, nil
		}
	}
	for _, tool := range tools {
		if !allowed[tool.Name] {
			continue
		}
		if c.backends.RequiresTargetApproval(plugin.Meta.Backend) &&
			tool.Name == OpWriteFile && targetApproval.RequiresCreateOnlyWriteConfirmation &&
			!targetApproval.CreateOnlyWritesAccepted {
			continue
		}
		filtered = append(filtered, tool)
	}
	return filtered, nil
}

// requireTargetApproval denies remote tools until their current target grant matches settings and digest.
func (c *Client) requireTargetApproval(ctx context.Context, inst plugins.Instance) error {
	if c.backends == nil {
		return nil
	}
	plugin, err := c.plugins.GetPlugin(ctx, inst.PluginID, inst.PluginVersion)
	if err != nil {
		return err
	}
	if !c.backends.RequiresTargetApproval(plugin.Meta.Backend) {
		return nil
	}
	if c.targets == nil {
		return ErrTargetUnapproved
	}
	if _, err := c.targets.ApprovedTarget(ctx, inst, plugin); err != nil {
		return ErrTargetUnapproved
	}
	return nil
}
