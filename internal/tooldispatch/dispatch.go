// Package tooldispatch authorizes worker tool calls against trusted bindings.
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
	tool, ok := d.bindings[name]
	if !ok || !d.policy.Authorize(tool) {
		return "", ErrDenied
	}
	worker, err := d.workers.Get(ctx, workerID)
	if err != nil {
		return "", fmt.Errorf("check worker: %w", err)
	}
	if worker.Status != workers.Running || worker.StopRequested || !contains(worker.Definition.Tools, name) {
		return "", ErrDenied
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return d.executor.Execute(ctx, workerID, copyTool(tool), args)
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
