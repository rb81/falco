// This file runs worker tool calls and worker skills. The worker runner needs
// tool bindings, which are built from the tools approved at start and then kept
// in line with the approvals saved in the UI: a tool approved or changed while
// the app runs is bound and approved at once, and a revoked tool stops working
// at once. No restart is needed.
package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"

	"falco/internal/runner"
	"falco/internal/skills"
	"falco/internal/tooldispatch"
	"falco/internal/toolpolicy"
	"falco/internal/web"
	"falco/internal/workers"
	"falco/internal/workertools"
)

// pluginSkillID is the bundled skill that explains tools from MCP servers.
const pluginSkillID = "mcp"

// toolKey identifies one exact tool version.
type toolKey struct{ server, name, version string }

// keyOf returns the identity used to compare approvals.
func keyOf(t toolpolicy.Tool) toolKey { return toolKey{t.ServerID, t.Name, t.Version} }

// guardedExecutor re-checks the stored approval right before a tool runs, so
// a revocation is effective even for a call the dispatcher already admitted.
type guardedExecutor struct {
	policy *toolpolicy.Store
	inner  tooldispatch.Executor
}

// Execute runs the tool only while the exact tool version is still approved.
func (g *guardedExecutor) Execute(ctx context.Context, workerID string, tool toolpolicy.Tool, args []byte) (string, error) {
	approved, err := g.policy.LoadApproved(ctx)
	if err != nil {
		return "", err
	}
	for _, t := range approved {
		if keyOf(t) == keyOf(tool) {
			return g.inner.Execute(ctx, workerID, tool, args)
		}
	}
	return "", tooldispatch.ErrDenied
}

// toolRuntime owns the worker dispatcher and the skills tied to its tools.
type toolRuntime struct {
	tools  *workertools.Tools
	policy *toolpolicy.Store
	skills *skills.Store

	disp   *tooldispatch.Dispatcher
	runner *runner.Runner // set once the runner exists; receives skill associations
	bound  []tooldispatch.Binding

	mu       sync.Mutex
	approved map[toolKey]bool // what the dispatcher currently approves
}

// newToolRuntime builds the dispatcher from the tools approved now.
func newToolRuntime(ctx context.Context, ws *workers.Store, exec tooldispatch.Executor,
	policy *toolpolicy.Store, sk *skills.Store, tools *workertools.Tools) (*toolRuntime, error) {
	bound, err := tools.Bindings(ctx)
	if err != nil {
		return nil, fmt.Errorf("load approved tools: %w", err)
	}
	disp, err := tooldispatch.New(ws, &guardedExecutor{policy: policy, inner: exec}, bound)
	if err != nil {
		return nil, fmt.Errorf("build tool dispatcher: %w", err)
	}
	t := &toolRuntime{tools: tools, policy: policy, skills: sk, disp: disp, bound: bound, approved: map[toolKey]bool{}}
	for _, b := range bound {
		if err := disp.Approve(b.Tool); err != nil {
			return nil, fmt.Errorf("approve tool: %w", err)
		}
		t.approved[keyOf(b.Tool)] = true
	}
	return t, nil
}

// associations returns one skill per bound tool. Each is a copy of the plugin
// skill, so a worker can load it whichever tool it was given.
func (t *toolRuntime) associations() []runner.SkillAssociation {
	out := make([]runner.SkillAssociation, 0, len(t.bound))
	for _, b := range t.bound {
		out = append(out, runner.SkillAssociation{ID: derivedSkillID(b.Name), Binding: b})
	}
	return out
}

// derivedSkillID names the per-tool copy of the plugin skill.
func derivedSkillID(alias string) string { return web.DerivedSkillPrefix + alias }

// sync brings the dispatcher, the runner's skill associations and the skill
// copies in line with the stored approvals. New and changed tools are bound
// first, then approvals are granted or revoked to match.
func (t *toolRuntime) sync(ctx context.Context) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	now, err := t.tools.Bindings(ctx)
	if err != nil {
		return err
	}
	current := map[toolKey]bool{}
	known := map[string]tooldispatch.Binding{}
	for _, b := range t.bound {
		known[b.Name] = b
	}
	changed := false
	for _, b := range now {
		current[keyOf(b.Tool)] = true
		old, ok := known[b.Name]
		if ok && keyOf(old.Tool) == keyOf(b.Tool) && bytes.Equal(old.Tool.Definition, b.Tool.Definition) {
			continue
		}
		if bindErr := t.disp.Bind(b); bindErr != nil {
			err = errors.Join(err, bindErr)
			continue
		}
		if ok && t.approved[keyOf(old.Tool)] {
			t.disp.Revoke(old.Tool)
			t.approved[keyOf(old.Tool)] = false
		}
		known[b.Name] = b
		changed = true
	}
	next := make([]tooldispatch.Binding, 0, len(known))
	for _, b := range known {
		next = append(next, b)
	}
	sort.Slice(next, func(i, j int) bool { return next[i].Name < next[j].Name })
	t.bound = next
	for _, b := range t.bound {
		k := keyOf(b.Tool)
		switch {
		case current[k] && !t.approved[k]:
			if approveErr := t.disp.Approve(b.Tool); approveErr != nil {
				err = errors.Join(err, approveErr)
			} else {
				t.approved[k] = true
			}
		case !current[k] && t.approved[k]:
			t.disp.Revoke(b.Tool)
			t.approved[k] = false
		}
	}
	if changed && t.runner != nil {
		err = errors.Join(err, t.runner.SetAssociations(t.associations()))
	}
	return errors.Join(err, t.syncSkills(ctx))
}

// syncSkills copies the plugin skill (core text and the user's preferences)
// to each tool's skill, writing only when something differs.
func (t *toolRuntime) syncSkills(ctx context.Context) error {
	src, err := t.skills.Get(ctx, pluginSkillID)
	if errors.Is(err, skills.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	var stale []skills.CoreSkill
	for _, b := range t.bound {
		id := derivedSkillID(b.Name)
		cur, err := t.skills.Get(ctx, id)
		if err != nil || cur.Core.Text != src.Core.Text || cur.Core.Version != src.Core.Version {
			stale = append(stale, skills.CoreSkill{ID: id, Version: src.Core.Version, Text: src.Core.Text})
		}
	}
	if len(stale) > 0 {
		if err := t.skills.SeedBundle(ctx, stale); err != nil {
			return err
		}
	}
	for _, b := range t.bound {
		id := derivedSkillID(b.Name)
		if cur, err := t.skills.Get(ctx, id); err == nil && cur.Preferences != src.Preferences {
			if err := t.skills.SetPreferences(ctx, id, src.Preferences); err != nil {
				return err
			}
		}
	}
	return nil
}
