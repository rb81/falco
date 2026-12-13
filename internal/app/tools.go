// This file runs worker tool calls and worker skills. The worker runner needs
// a fixed set of tool bindings when it starts, so the dispatcher is built from
// the tools approved at that moment. Approvals are still checked live: a tool
// revoked in the UI stops working at once, and a tool approved or changed after
// start needs a restart (reported as restart_required).
package app

import (
	"context"
	"errors"
	"fmt"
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

	disp  *tooldispatch.Dispatcher
	bound []tooldispatch.Binding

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

// sync brings the dispatcher approvals and the skill copies in line with the
// stored approvals. restart is true when an approved tool is not one the
// dispatcher was built with.
func (t *toolRuntime) sync(ctx context.Context) (restart bool, err error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	now, err := t.tools.Bindings(ctx)
	if err != nil {
		return false, err
	}
	current := map[toolKey]bool{}
	for _, b := range now {
		current[keyOf(b.Tool)] = true
	}
	for _, b := range t.bound {
		k := keyOf(b.Tool)
		switch {
		case current[k] && !t.approved[k]:
			if err = errors.Join(err, t.disp.Approve(b.Tool)); err == nil {
				t.approved[k] = true
			}
		case !current[k] && t.approved[k]:
			t.disp.Revoke(b.Tool)
			t.approved[k] = false
		}
	}
	boundSet := map[toolKey]bool{}
	for _, b := range t.bound {
		boundSet[keyOf(b.Tool)] = true
	}
	for k := range current {
		if !boundSet[k] {
			restart = true
		}
	}
	return restart, errors.Join(err, t.syncSkills(ctx))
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
