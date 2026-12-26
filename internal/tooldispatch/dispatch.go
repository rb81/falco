// Package tooldispatch authorizes worker tool calls against trusted bindings.
// See docs/tool-dispatch.md.
package tooldispatch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"falco/internal/toolpolicy"
	"falco/internal/workers"
)

// MaxArgsBytes bounds the raw JSON object passed to the executor.
const MaxArgsBytes = 32 << 10

var (
	// ErrDenied means the requested tool is not available to this worker.
	ErrDenied = errors.New("tool dispatch denied")
	// ErrInvalidConfig means a trusted binding is invalid or ambiguous.
	ErrInvalidConfig = errors.New("invalid tool dispatcher configuration")
	// ErrInvalidArgs means the arguments are not a bounded UTF-8 JSON object.
	ErrInvalidArgs = errors.New("invalid tool arguments")
)

// Binding associates one model-visible name with one exact server tool.
type Binding struct {
	Name string
	Tool toolpolicy.Tool
}

// Executor invokes the exact trusted tool identity passed by the dispatcher.
type Executor interface {
	Execute(ctx context.Context, workerID string, tool toolpolicy.Tool, args []byte) (string, error)
}

// Dispatcher owns its policy and immutable bindings; it must not be copied.
type Dispatcher struct {
	gate     gate
	policy   toolpolicy.Policy
	workers  *workers.Store
	executor Executor
	bindings map[string]toolpolicy.Tool
}

// New validates and copies trusted bindings without granting any approvals.
func New(store *workers.Store, executor Executor, bindings []Binding) (*Dispatcher, error) {
	if store == nil || executor == nil || len(bindings) > toolpolicy.MaxApprovals {
		return nil, ErrInvalidConfig
	}
	d := &Dispatcher{gate: gate{changed: make(chan struct{})}, workers: store, executor: executor, bindings: make(map[string]toolpolicy.Tool, len(bindings))}
	// One server tool gets only one model-visible name, even across versions.
	targets := make(map[[2]string]struct{}, len(bindings))
	var validation toolpolicy.Policy
	for _, binding := range bindings {
		if !validName(binding.Name) {
			return nil, ErrInvalidConfig
		}
		if _, exists := d.bindings[binding.Name]; exists {
			return nil, ErrInvalidConfig
		}
		target := [2]string{binding.Tool.ServerID, binding.Tool.Name}
		if _, exists := targets[target]; exists {
			return nil, ErrInvalidConfig
		}
		if err := validation.Approve(binding.Tool); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrInvalidConfig, err)
		}
		targets[target] = struct{}{}
		d.bindings[binding.Name] = copyTool(binding.Tool)
	}
	return d, nil
}

// validName rejects ambiguous or oversized model-visible names.
func validName(name string) bool {
	return name != "" && len(name) <= toolpolicy.MaxIdentifierBytes &&
		utf8.ValidString(name) && !strings.ContainsRune(name, 0) && name == strings.TrimSpace(name)
}

// copyTool separates mutable definition bytes across trust boundaries.
func copyTool(tool toolpolicy.Tool) toolpolicy.Tool {
	tool.Definition = append([]byte(nil), tool.Definition...)
	return tool
}

// Bind adds a binding, or replaces the binding of the same name (for example
// when a server reports a new version of a tool). It grants no approval. It
// waits for calls already in flight, like Approve and Revoke do.
func (d *Dispatcher) Bind(binding Binding) error {
	if !validName(binding.Name) {
		return ErrInvalidConfig
	}
	var validation toolpolicy.Policy
	if err := validation.Approve(binding.Tool); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidConfig, err)
	}
	d.gate.lock()
	defer d.gate.unlock()
	for name, tool := range d.bindings {
		if name != binding.Name && tool.ServerID == binding.Tool.ServerID && tool.Name == binding.Tool.Name {
			return ErrInvalidConfig
		}
	}
	d.bindings[binding.Name] = copyTool(binding.Tool)
	return nil
}

// Approve explicitly grants one exact tool identity; configuration alone never grants access.
func (d *Dispatcher) Approve(tool toolpolicy.Tool) error {
	d.gate.lock()
	defer d.gate.unlock()
	return d.policy.Approve(tool)
}

// Revoke removes an exact approval after all earlier dispatches have returned.
func (d *Dispatcher) Revoke(tool toolpolicy.Tool) bool {
	d.gate.lock()
	defer d.gate.unlock()
	return d.policy.Revoke(tool)
}

// RevokeTool removes all approvals for one server tool after earlier dispatches return.
func (d *Dispatcher) RevokeTool(serverID, name string) int {
	d.gate.lock()
	defer d.gate.unlock()
	return d.policy.RevokeTool(serverID, name)
}

// RevokeServer removes all approvals for a server after earlier dispatches return.
func (d *Dispatcher) RevokeServer(serverID string) int {
	d.gate.lock()
	defer d.gate.unlock()
	return d.policy.RevokeServer(serverID)
}

// Call checks the current worker and approval before invoking the bound executor.
func (d *Dispatcher) Call(ctx context.Context, workerID, name string, args []byte) (string, error) {
	return d.CallWith(ctx, workerID, name, args, nil)
}

// Matches reports whether trusted configuration names this exact immutable binding.
// It does not grant approval.
func (d *Dispatcher) Matches(binding Binding) bool {
	tool, ok := d.bindings[binding.Name]
	return ok && tool.ServerID == binding.Tool.ServerID && tool.Name == binding.Tool.Name &&
		tool.Version == binding.Tool.Version && bytes.Equal(tool.Definition, binding.Tool.Definition)
}

// HasBinding reports whether an alias is reserved by trusted dispatcher configuration.
func (d *Dispatcher) HasBinding(name string) bool {
	_, ok := d.bindings[name]
	return ok
}

// DatabasePath identifies the worker database used for scope decisions.
func (d *Dispatcher) DatabasePath(ctx context.Context) (string, error) {
	return d.workers.DatabasePath(ctx)
}

// WithAuthorized runs trusted core work under the same admission guard as dispatch.
// The callback must not re-enter the dispatcher or change its policy.
func (d *Dispatcher) WithAuthorized(ctx context.Context, workerID, name string, action func() error) error {
	return d.WithAuthorizedNames(ctx, workerID, []string{name}, action)
}

// WithAuthorizedNames protects one core use of several tools against revocation.
// The action must not re-enter the dispatcher; worker state remains a snapshot.
func (d *Dispatcher) WithAuthorizedNames(ctx context.Context, workerID string, names []string, action func() error) error {
	if action == nil || len(names) == 0 || len(names) > toolpolicy.MaxApprovals {
		return ErrInvalidConfig
	}
	if err := d.gate.enter(ctx); err != nil {
		return err
	}
	defer d.gate.leave()
	for _, name := range names {
		if _, err := d.authorized(ctx, workerID, name); err != nil {
			return err
		}
	}
	return action()
}

// CallWith runs trusted core preparation only after authorization, before execution.
// Preparation shares the revocation guard and must not re-enter this dispatcher.
func (d *Dispatcher) CallWith(ctx context.Context, workerID, name string, args []byte, prepare func() error) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if len(args) == 0 || len(args) > MaxArgsBytes {
		return "", ErrInvalidArgs
	}
	args = append([]byte(nil), args...)
	trimmed := bytes.Trim(args, " \t\r\n")
	if len(trimmed) == 0 || trimmed[0] != '{' || !utf8.Valid(args) || !json.Valid(args) {
		return "", ErrInvalidArgs
	}
	// Admission lasts through invocation so revocation waits for in-flight work.
	if err := d.gate.enter(ctx); err != nil {
		return "", err
	}
	defer d.gate.leave()
	tool, err := d.authorized(ctx, workerID, name)
	if err != nil {
		return "", err
	}
	if prepare != nil {
		if err := prepare(); err != nil {
			return "", err
		}
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return d.executor.Execute(ctx, workerID, copyTool(tool), unwrapJSONStrings(tool.Definition, args))
}

// unwrapJSONStrings repairs a common model slip: an argument the tool's schema
// declares as an array or object, sent as a string that holds that JSON. Only
// top-level arguments whose string parses to the declared kind are changed;
// everything else is passed through untouched and checked by the tool.
func unwrapJSONStrings(definition, args []byte) []byte {
	var def struct {
		Schema struct {
			Properties map[string]struct {
				Type string `json:"type"`
			} `json:"properties"`
		} `json:"input_schema"`
	}
	if json.Unmarshal(definition, &def) != nil || len(def.Schema.Properties) == 0 {
		return args
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(args, &fields) != nil {
		return args
	}
	changed := false
	for name, raw := range fields {
		kind := def.Schema.Properties[name].Type
		if kind != "array" && kind != "object" {
			continue
		}
		var text string
		if json.Unmarshal(raw, &text) != nil {
			continue
		}
		inner := bytes.TrimSpace([]byte(text))
		if len(inner) == 0 || !json.Valid(inner) || (kind == "array") != (inner[0] == '[') || (kind == "object") != (inner[0] == '{') {
			continue
		}
		fields[name] = json.RawMessage(inner)
		changed = true
	}
	if !changed {
		return args
	}
	out, err := json.Marshal(fields)
	if err != nil || len(out) > MaxArgsBytes {
		return args
	}
	return out
}

// authorized checks approval and current scope while the caller holds admission.
func (d *Dispatcher) authorized(ctx context.Context, workerID, name string) (toolpolicy.Tool, error) {
	tool, ok := d.bindings[name]
	if !ok || !d.policy.Authorize(tool) {
		return toolpolicy.Tool{}, ErrDenied
	}
	worker, err := d.workers.Get(ctx, workerID)
	if err != nil {
		return toolpolicy.Tool{}, fmt.Errorf("check worker: %w", err)
	}
	if worker.Status != workers.Running || worker.StopRequested || !contains(worker.Definition.Tools, name) {
		return toolpolicy.Tool{}, ErrDenied
	}
	if err := ctx.Err(); err != nil {
		return toolpolicy.Tool{}, err
	}
	return tool, nil
}

// contains checks exact worker scope without interpreting aliases.
func contains(names []string, name string) bool {
	for _, candidate := range names {
		if candidate == name {
			return true
		}
	}
	return false
}
