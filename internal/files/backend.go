// This file defines the generic host-backend contract and executes authorized files tools.
package files

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"sync"
	"time"

	"falco/internal/pluginrt"
	"falco/internal/plugins"
	"falco/internal/toolpolicy"
)

const (
	DefaultCallTimeout      = 30 * time.Second
	referenceCleanupTimeout = 5 * time.Second
)

var backendNamePattern = regexp.MustCompile(`^[a-z][a-z0-9-]{0,63}$`)

// BackendConfig contains host-owned per-instance configuration for a registered backend.
type BackendConfig struct {
	InstanceID     string
	PluginDigest   [sha256.Size]byte
	Settings       map[string]any
	Secrets        map[string]string
	TargetApproval *TargetApproval
}

// BackendRequest contains one validated fixed operation and its resolved opaque references.
type BackendRequest struct {
	InstanceID string
	Operation  string
	Arguments  json.RawMessage
	References map[string]ResolvedReference
}

// Backend performs one operation inside the backend's own confinement boundary.
type Backend interface {
	Execute(ctx context.Context, request BackendRequest) (json.RawMessage, error)
}

// CallScopedBackend marks a backend wrapper whose sensitive resources must be closed after one runtime call.
type CallScopedBackend interface {
	Backend
	Close() error
	CallScoped()
}

// BackendFactory constructs an implementation selected by plugin metadata.
type BackendFactory func(context.Context, BackendConfig) (Backend, error)

// BackendRegistry maps generic backend names to host-owned implementations.
type BackendRegistry struct {
	mu        sync.RWMutex
	factories map[string]backendRegistration
}

type backendRegistration struct {
	factory    BackendFactory
	operations map[string]bool
	target     TargetPolicy
}

// NewBackendRegistry creates an empty backend registry.
func NewBackendRegistry() *BackendRegistry {
	return &BackendRegistry{factories: make(map[string]backendRegistration)}
}

// Register adds one backend implementation without associating it with a plugin ID.
func (r *BackendRegistry) Register(name string, factory BackendFactory) error {
	return r.RegisterOperations(name, allOperationNames(), nil, factory)
}

// RegisterOperations adds a backend with an explicit fixed operation allow-list.
func (r *BackendRegistry) RegisterOperations(name string, operations []string, policy TargetPolicy, factory BackendFactory) error {
	if r == nil || !backendNamePattern.MatchString(name) || factory == nil {
		return ErrBackendUnavailable
	}
	allowed := make(map[string]bool, len(operations))
	for _, operation := range operations {
		if !knownOperation(operation) || allowed[operation] {
			return ErrBackendUnavailable
		}
		allowed[operation] = true
	}
	if len(allowed) == 0 || policy != nil && !validTargetPolicy(policy) {
		return ErrBackendUnavailable
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.factories[name]; exists {
		return ErrBackendUnavailable
	}
	r.factories[name] = backendRegistration{factory: factory, operations: allowed, target: policy}
	return nil
}

// Resolve creates the implementation named in validated plugin metadata.
func (r *BackendRegistry) Resolve(ctx context.Context, name string, config BackendConfig) (Backend, error) {
	if r == nil || !backendNamePattern.MatchString(name) {
		return nil, ErrBackendUnavailable
	}
	r.mu.RLock()
	registration := r.factories[name]
	r.mu.RUnlock()
	if registration.factory == nil {
		return nil, ErrBackendUnavailable
	}
	if registration.target != nil {
		approval := config.TargetApproval
		if approval == nil || approval.InstanceID != config.InstanceID ||
			approval.Backend != name || approval.PluginDigest != config.PluginDigest ||
			!targetApprovalMatchesSpec(*approval, registration.target, config.Settings) {
			return nil, ErrTargetUnapproved
		}
	} else if config.TargetApproval != nil {
		return nil, ErrTargetUnapproved
	}
	config.Settings = cloneAnyMap(config.Settings)
	config.Secrets = cloneStringMap(config.Secrets)
	if config.TargetApproval != nil {
		copy := *config.TargetApproval
		config.TargetApproval = &copy
	}
	backend, err := registration.factory(ctx, config)
	if err != nil || backend == nil {
		return nil, ErrBackendUnavailable
	}
	return backend, nil
}

// targetApprovalMatchesSpec binds an approved grant to the selected backend's current target and risk requirement.
func targetApprovalMatchesSpec(approval TargetApproval, policy TargetPolicy, settings map[string]any) bool {
	if policy == nil {
		return false
	}
	spec, err := policy.InspectTarget(settings)
	return err == nil && spec.Endpoint == approval.Endpoint && spec.Root == approval.Root &&
		spec.ServerRoot == approval.ServerRoot && spec.HostKeyPin == approval.HostKeyPin &&
		validateTargetApproval(approval, policy, spec.NonAtomicMutations,
			spec.SupportsCreateOnlyWrites, spec.RequiresCreateOnlyWriteConfirmation) == nil
}

// SupportedOperations returns a copy of the backend's host-declared fixed operation set.
func (r *BackendRegistry) SupportedOperations(name string) []string {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	registration := r.factories[name]
	r.mu.RUnlock()
	if registration.factory == nil {
		return nil
	}
	out := make([]string, 0, len(registration.operations))
	for _, operation := range allOperationNames() {
		if registration.operations[operation] {
			out = append(out, operation)
		}
	}
	return out
}

// TargetPolicy returns the host policy for a backend that needs explicit endpoint approval.
func (r *BackendRegistry) TargetPolicy(name string) (TargetPolicy, bool) {
	if r == nil {
		return nil, false
	}
	r.mu.RLock()
	registration, ok := r.factories[name]
	r.mu.RUnlock()
	return registration.target, ok && registration.target != nil
}

// RequiresTargetApproval reports whether a registered backend is bound to an endpoint grant.
func (r *BackendRegistry) RequiresTargetApproval(name string) bool {
	_, ok := r.TargetPolicy(name)
	return ok
}

// supports reports whether a registered backend permits one fixed operation.
func (r *BackendRegistry) supports(name, operation string) bool {
	if r == nil {
		return false
	}
	r.mu.RLock()
	registration := r.factories[name]
	r.mu.RUnlock()
	return registration.factory != nil && registration.operations[operation]
}

// allOperationNames returns the adapter's operation names in stable order.
func allOperationNames() []string {
	return []string{OpListFiles, OpReadFile, OpSearchFiles, OpWriteFile, OpReplaceFile, OpMoveFile, OpDeleteFile}
}

// knownOperation checks whether operation belongs to the fixed files contract.
func knownOperation(operation string) bool {
	for _, candidate := range allOperationNames() {
		if candidate == operation {
			return true
		}
	}
	return false
}

// validTargetPolicy rejects a nil implementation hidden in a non-nil interface.
func validTargetPolicy(policy TargetPolicy) bool { return policy != nil }

// NewRuntime creates a client that can execute calls through the plugin runtime.
func NewRuntime(engine pluginrt.Engine, store *plugins.Store, policy *toolpolicy.Store, refs *ReferenceStore, backends *BackendRegistry, timeout time.Duration) *Client {
	client := New(store, policy)
	client.engine, client.refs, client.backends = engine, refs, backends
	if timeout > 0 {
		client.timeout = timeout
	}
	return client
}

// Execute revalidates authorization, binds one host operation, and frames only
// the strict backend result. JavaScript receives an acknowledgement, not data.
func (c *Client) Execute(ctx context.Context, _ string, tool toolpolicy.Tool, args []byte) (string, error) {
	if c == nil || c.engine == nil || c.refs == nil || c.backends == nil || ctx == nil {
		return "", ErrBackendUnavailable
	}
	inst, err := c.AuthorizeRequest(ctx, tool, args)
	if err != nil {
		return "", err
	}
	plugin, err := c.plugins.GetPlugin(ctx, inst.PluginID, inst.PluginVersion)
	if err != nil {
		return "", err
	}
	if plugin.Meta.Backend == "" {
		return "", ErrBackendUnavailable
	}
	var target *TargetApproval
	if c.backends.RequiresTargetApproval(plugin.Meta.Backend) {
		if c.targets == nil {
			return "", ErrTargetUnapproved
		}
		approved, err := c.targets.ApprovedTarget(ctx, inst, plugin)
		if err != nil {
			return "", ErrTargetUnapproved
		}
		target = &approved
	}
	runtimeCall, settings, err := c.plugins.RuntimeConfig(ctx, inst.ID)
	if errors.Is(err, plugins.ErrUnapproved) {
		return "", ErrDisabled
	}
	if err != nil {
		return "", err
	}
	refs, err := resolveRequestReferences(ctx, c.refs, inst.ID, tool.Name, args)
	if err != nil {
		return "", err
	}
	backend, err := c.backends.Resolve(ctx, plugin.Meta.Backend, BackendConfig{
		InstanceID: inst.ID, PluginDigest: plugin.Digest, Settings: settings,
		Secrets: runtimeCall.Secrets, TargetApproval: target,
	})
	if err != nil {
		return "", err
	}
	if scoped, ok := backend.(CallScopedBackend); ok {
		defer scoped.Close()
	}
	request := BackendRequest{
		InstanceID: inst.ID, Operation: tool.Name,
		Arguments: append(json.RawMessage(nil), args...), References: refs,
	}
	capability := &operationCapability{
		client: c, tool: tool, args: append([]byte(nil), args...),
		backend: backend, request: request,
		instanceID: inst.ID, target: target, targets: c.targets,
	}
	runtimeCall.Operation = tool.Name
	runtimeCall.Request = map[string]any{
		"args":     json.RawMessage(args),
		"settings": settings,
	}
	runtimeCall.FileOperation = capability
	runtimeCall.State = pluginrt.NewMemoryStateStore()

	timeout := c.timeout
	if timeout <= 0 {
		timeout = DefaultCallTimeout
	}
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	response, callErr := c.engine.Call(callCtx, runtimeCall)
	if capabilityErr := capability.err(); capabilityErr != nil {
		cleanupErr := c.retireUncertain(callCtx, inst.ID, tool.Name, args)
		if errors.Is(capabilityErr, ErrDisabled) || errors.Is(capabilityErr, ErrToolDenied) ||
			errors.Is(capabilityErr, ErrToolChanged) || errors.Is(capabilityErr, ErrInvalidArguments) {
			return "", errors.Join(capabilityErr, cleanupErr)
		}
		if errors.Is(capabilityErr, ErrMutationUncertain) {
			return "", errors.Join(ErrBackendOperation, ErrMutationUncertain, cleanupErr)
		}
		if errors.Is(capabilityErr, ErrOutputTooLarge) {
			return "", uncertainMutationFailure(tool.Name, errors.Join(ErrBackendOperation, cleanupErr))
		}
		if IsPeerFailure(capabilityErr) {
			// These categories are fixed, safe texts (login rejected, folder not found, ...). Keeping one
			// lets the owner and the agent see what to fix instead of a bare "operation failed".
			return "", errors.Join(ErrBackendOperation, capabilityErr, cleanupErr)
		}
		return "", errors.Join(ErrBackendOperation, cleanupErr)
	}
	if callErr != nil {
		failure := errors.Join(ErrPluginExecution, c.retireUncertain(callCtx, inst.ID, tool.Name, args))
		if capability.called() {
			failure = uncertainMutationFailure(tool.Name, failure)
		}
		return "", failure
	}
	if !capability.called() {
		return "", ErrCapabilityMissing
	}
	var ack struct {
		OK *bool `json:"ok"`
	}
	if decodeStrict(response.Output, &ack) != nil || ack.OK == nil || !*ack.OK {
		return "", uncertainMutationFailure(tool.Name, errors.Join(ErrPluginExecution, c.retireUncertain(callCtx, inst.ID, tool.Name, args)))
	}
	raw, ok := capability.result()
	if !ok {
		return "", uncertainMutationFailure(tool.Name, errors.Join(ErrBackendOperation, c.retireUncertain(callCtx, inst.ID, tool.Name, args)))
	}
	result, err := c.ValidateOutput(callCtx, tool, args, raw, c.refs)
	if err != nil {
		return "", uncertainMutationFailure(tool.Name, errors.Join(err, c.retireUncertain(callCtx, inst.ID, tool.Name, args)))
	}
	return result, nil
}

// uncertainMutationFailure warns about a dispatched mutation whose completion could not be validated.
func uncertainMutationFailure(operation string, failure error) error {
	if operation == OpWriteFile || mutationOperation(operation) {
		return errors.Join(failure, ErrMutationUncertain)
	}
	return failure
}

// operationCapability binds one backend request to one runtime call.
type operationCapability struct {
	mu         sync.Mutex
	client     *Client
	tool       toolpolicy.Tool
	args       []byte
	backend    Backend
	request    BackendRequest
	instanceID string
	target     *TargetApproval
	targets    *TargetApprovals
	used       bool
	output     json.RawMessage
	errVal     error
}

// Execute runs the bound operation once and retains its result outside JavaScript.
func (c *operationCapability) Execute(ctx context.Context) (json.RawMessage, error) {
	c.mu.Lock()
	if c.used {
		c.mu.Unlock()
		return nil, ErrToolDenied
	}
	c.used = true
	c.mu.Unlock()
	if _, err := c.client.AuthorizeRequest(ctx, c.tool, c.args); err != nil {
		c.saveError(err)
		return nil, err
	}
	var output json.RawMessage
	execute := func() error {
		if _, err := c.client.AuthorizeRequest(ctx, c.tool, c.args); err != nil {
			return err
		}
		var err error
		output, err = c.backend.Execute(ctx, c.request)
		return err
	}
	var err error
	if c.target != nil {
		err = c.targets.withCurrentApproval(ctx, c.instanceID, *c.target, execute)
	} else {
		release, leaseErr := c.client.plugins.AcquireAuthorizationLease(ctx, c.instanceID)
		if leaseErr != nil {
			err = ErrToolChanged
		} else {
			defer release()
			err = execute()
		}
	}
	if err != nil {
		c.saveError(err)
		return nil, err
	}
	if len(output) == 0 || len(output) > MaxPluginReplyBytes {
		c.saveError(ErrOutputTooLarge)
		return nil, ErrOutputTooLarge
	}
	c.mu.Lock()
	c.output = append(json.RawMessage(nil), output...)
	c.mu.Unlock()
	return json.RawMessage(`{"ok":true}`), nil
}

// sameTargetApproval compares every field that grants a backend access to one remote root.
func sameTargetApproval(left, right TargetApproval) bool {
	return left == right
}

// called reports whether the plugin used the call-scoped capability.
func (c *operationCapability) called() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.used
}

// err returns a backend or authorization failure without exposing it to plugin code.
func (c *operationCapability) err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.errVal
}

// result returns a private copy of the backend's validated-size reply.
func (c *operationCapability) result() (json.RawMessage, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.output) == 0 {
		return nil, false
	}
	return append(json.RawMessage(nil), c.output...), true
}

// saveError retains the first failure for the adapter after runtime unwinding.
func (c *operationCapability) saveError(err error) {
	c.mu.Lock()
	if c.errVal == nil {
		c.errVal = err
	}
	c.mu.Unlock()
}

// retireUncertain invalidates the old reference after a possibly completed mutation.
func (c *Client) retireUncertain(ctx context.Context, instanceID, operation string, args []byte) error {
	if !mutationOperation(operation) {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), referenceCleanupTimeout)
	defer cancel()
	if err := retireMutationReference(cleanupCtx, c.refs, instanceID, operation, args); err != nil {
		return ErrReferenceCleanup
	}
	return nil
}

// resolveRequestReferences replaces every supplied public ID with its instance-bound locator.
func resolveRequestReferences(ctx context.Context, refs *ReferenceStore, instanceID, operation string, args []byte) (map[string]ResolvedReference, error) {
	var request struct {
		FileID              string `json:"file_id"`
		FolderID            string `json:"folder_id"`
		ParentID            string `json:"parent_id"`
		DestinationFolderID string `json:"destination_folder_id"`
		After               string `json:"after"`
	}
	// Authorization has already checked the complete operation-specific schema.
	// Decode only reference fields here; strict decoding would reject valid
	// operation fields such as a write's name and text.
	if err := json.Unmarshal(args, &request); err != nil {
		return nil, ErrInvalidArguments
	}
	values := []struct {
		key, id, kind string
	}{
		{"file_id", request.FileID, ReferenceFile},
		{"folder_id", request.FolderID, ReferenceFolder},
		{"parent_id", request.ParentID, ReferenceFolder},
		{"destination_folder_id", request.DestinationFolderID, ReferenceFolder},
		{"after", request.After, ReferenceCursor},
	}
	result := make(map[string]ResolvedReference)
	for _, value := range values {
		if value.id == "" {
			continue
		}
		resolved, err := refs.Resolve(ctx, instanceID, value.id, value.kind)
		if err != nil {
			return nil, err
		}
		result[value.key] = resolved
	}
	if cursor, ok := result["after"]; ok {
		scope, err := requestCursorScope(ctx, refs, instanceID, operation, args)
		if err != nil || cursor.ETag != scope {
			return nil, ErrReferenceNotFound
		}
	}
	return result, nil
}

// ResolveRequestReferences resolves one already-validated files request's opaque IDs.
// Callers must separately authorize the instance and recheck any target grant.
func ResolveRequestReferences(ctx context.Context, refs *ReferenceStore, instanceID, operation string, args []byte) (map[string]ResolvedReference, error) {
	return resolveRequestReferences(ctx, refs, instanceID, operation, args)
}

// requestCursorScope binds a continuation to its operation, folder, and search query.
func requestCursorScope(ctx context.Context, refs *ReferenceStore, instanceID, operation string, args []byte) (string, error) {
	var request struct {
		FolderID string `json:"folder_id"`
		Query    string `json:"query"`
		Limit    *int   `json:"limit"`
		After    string `json:"after"`
	}
	if err := decodeStrict(args, &request); err != nil ||
		(operation != OpListFiles && operation != OpSearchFiles) {
		return "", ErrInvalidArguments
	}
	folder := ""
	if request.FolderID != "" {
		resolved, err := refs.Resolve(ctx, instanceID, request.FolderID, ReferenceFolder)
		if err != nil {
			return "", err
		}
		folder = resolved.Locator
	}
	sum := sha256.Sum256([]byte(instanceID + "\x00" + operation + "\x00" + folder + "\x00" + request.Query))
	return hex.EncodeToString(sum[:]), nil
}

// cloneAnyMap copies a settings map before passing it to a backend factory.
func cloneAnyMap(source map[string]any) map[string]any {
	if source == nil {
		return nil
	}
	out := make(map[string]any, len(source))
	for key, value := range source {
		out[key] = value
	}
	return out
}

// cloneStringMap copies secrets so a backend cannot mutate runtime state.
func cloneStringMap(source map[string]string) map[string]string {
	if source == nil {
		return nil
	}
	out := make(map[string]string, len(source))
	for key, value := range source {
		out[key] = value
	}
	return out
}
