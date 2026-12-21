// These tests exercise on-demand loading through live dispatcher and worker policy.
package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"falco/internal/results"
	"falco/internal/skills"
	"falco/internal/tooldispatch"
	"falco/internal/toolpolicy"
	"falco/internal/workers"
)

var _ Tools = (*tooldispatch.Dispatcher)(nil)

// skillExecutor adapts a local test function without connecting an external service.
type skillExecutor func(context.Context, string, toolpolicy.Tool, []byte) (string, error)

// Execute delegates to the deterministic test executor.
func (f skillExecutor) Execute(ctx context.Context, id string, tool toolpolicy.Tool, args []byte) (string, error) {
	return f(ctx, id, tool, args)
}

// skillFixture creates stores and an unapproved dispatcher with a trusted association.
func skillFixture(t *testing.T, executor skillExecutor) (*workers.Store, *results.Store, *skills.Store, *tooldispatch.Dispatcher, SkillAssociation) {
	t.Helper()
	ctx := context.Background()
	ws, rs := stores(t, results.Limits{ChunkBytes: 256, MaxBytes: 1024})
	path, err := ws.DatabasePath(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ss, err := skills.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ss.Close() })
	if err := ss.SeedBundle(ctx, []skills.CoreSkill{{ID: "research", Version: "1", Text: "trusted core"}}); err != nil {
		t.Fatal(err)
	}
	if err := ss.SetPreferences(ctx, "research", "user preference"); err != nil {
		t.Fatal(err)
	}
	a := SkillAssociation{ID: "research", Binding: tooldispatch.Binding{
		Name: "search", Tool: toolpolicy.Tool{
			ServerID: "configured-server", Name: "query", Version: "1",
			Definition: json.RawMessage(`{"inputSchema":{"type":"object"}}`),
		},
	}}
	d, err := tooldispatch.New(ws, executor, []tooldispatch.Binding{a.Binding})
	if err != nil {
		t.Fatal(err)
	}
	return ws, rs, ss, d, a
}

// TestSkillsLoadOnlyOnDemand verifies explicit and related calls, refreshed preferences and no eager text.
func TestSkillsLoadOnlyOnDemand(t *testing.T) {
	for _, explicit := range []bool{false, true} {
		t.Run(map[bool]string{false: "related", true: "explicit"}[explicit], func(t *testing.T) {
			ctx := context.Background()
			executions := 0
			ws, rs, ss, d, a := skillFixture(t, func(context.Context, string, toolpolicy.Tool, []byte) (string, error) {
				executions++
				return "local result", nil
			})
			if err := d.Approve(a.Binding.Tool); err != nil {
				t.Fatal(err)
			}
			createWorker(t, ws, 4, 10)
			turns := 0
			model := modelFunc(func(_ context.Context, req Request) (Turn, error) {
				turns++
				if !allowed(req.Definition.Tools, LoadSkillTool) {
					t.Fatal("core load operation not exposed")
				}
				if turns == 1 {
					if len(req.Skills) != 0 || len(req.SkillPlaceholders) != 0 {
						t.Fatal("eager skill loading")
					}
					if len(req.SkillIndex) != 1 || req.SkillIndex[0].ID != "research" || req.SkillIndex[0].Tool != "search" {
						t.Fatalf("authorized index missing: %#v", req.SkillIndex)
					}
				} else {
					want := "user preference"
					if turns == 3 {
						want = "updated preference"
					}
					if len(req.Skills) != 1 || req.Skills[0].Core.Text != "trusted core" ||
						req.Skills[0].Preferences != want {
						t.Fatalf("separate loaded skill: %#v", req.Skills)
					}
					if req.Messages[len(req.Messages)-1].ToolCallID == "" {
						t.Fatal("load lost its paired call ID")
					}
					req.Skills[0].Core.Text = "model mutation"
					if turns == 3 {
						return Turn{Complete: &Completion{Output: "done", Summary: "done"}}, nil
					}
					if err := ss.SetPreferences(ctx, a.ID, "updated preference"); err != nil {
						t.Fatal(err)
					}
				}
				name, args := "search", `{}`
				if explicit || turns == 2 {
					name, args = LoadSkillTool, `{"skill_id":"research"}`
				}
				return Turn{Call: &ToolCall{Name: name, Arguments: []byte(args)}}, nil
			})
			r, err := NewWithSkills(ctx, ws, rs, model, d, ss, []SkillAssociation{a}, 1, 4)
			if err != nil {
				t.Fatal(err)
			}
			// Mutating construction input must not change the retained association.
			a.Binding.Tool.Definition[0] = 'x'
			if _, err := r.RunNext(ctx); err != nil {
				t.Fatal(err)
			}
			wantExecutions := 1
			if explicit {
				wantExecutions = 0
			}
			if executions != wantExecutions {
				t.Fatalf("external executions = %d", executions)
			}
		})
	}
}

// TestRunnerPrunesSkillsWithoutReplayingLoads exercises eviction and reload in actual model turns.
func TestRunnerPrunesSkillsWithoutReplayingLoads(t *testing.T) {
	ctx := context.Background()
	ws, rs, ss, d, a := skillFixture(t, func(context.Context, string, toolpolicy.Tool, []byte) (string, error) {
		t.Fatal("explicit load dispatched")
		return "", nil
	})
	if err := d.Approve(a.Binding.Tool); err != nil {
		t.Fatal(err)
	}
	var bundle []skills.CoreSkill
	var associations []SkillAssociation
	for i := 0; i < 8; i++ {
		id := fmt.Sprintf("skill-%d", i)
		bundle = append(bundle, skills.CoreSkill{ID: id, Version: "1", Text: strings.Repeat("x", skills.MaxCoreBytes)})
		associations = append(associations, SkillAssociation{ID: id, Binding: a.Binding})
	}
	if err := ss.SeedBundle(ctx, bundle); err != nil {
		t.Fatal(err)
	}
	createWorker(t, ws, 12, 10)
	turns := 0
	model := modelFunc(func(_ context.Context, req Request) (Turn, error) {
		turns++
		if turns == 1 && len(req.Skills) != 0 {
			t.Fatal("bundle was eagerly loaded")
		}
		if turns == 9 {
			if len(req.Messages) != 8 {
				t.Fatal("skill eviction pruned tool history")
			}
			for _, skill := range req.Skills {
				if skill.Core.ID == "skill-0" {
					t.Fatal("oldest skill retained or reloaded from transcript")
				}
				if !slices.ContainsFunc(req.SkillPlaceholders, func(p SkillPlaceholder) bool {
					return p.ID == "skill-0" && p.ReloadTool == LoadSkillTool
				}) {
					t.Fatalf("evicted skill has no reload marker: %#v", req.SkillPlaceholders)
				}
			}
			if err := ss.SetPreferences(ctx, "skill-0", "fresh preference"); err != nil {
				t.Fatal(err)
			}
			return Turn{Call: &ToolCall{Name: LoadSkillTool, Arguments: []byte(`{"skill_id":"skill-0"}`)}}, nil
		}
		if turns == 10 {
			latest := req.Skills[len(req.Skills)-1]
			if latest.Core.ID != "skill-0" || latest.Preferences != "fresh preference" || len(req.Messages) != 9 {
				t.Fatalf("fresh reload or history lost: %#v", latest)
			}
			if slices.ContainsFunc(req.SkillPlaceholders, func(p SkillPlaceholder) bool { return p.ID == "skill-0" }) {
				t.Fatal("reload retained stale placeholder")
			}
			return Turn{Complete: &Completion{Output: "done", Summary: "done"}}, nil
		}
		return Turn{Call: &ToolCall{Name: LoadSkillTool, Arguments: []byte(fmt.Sprintf(`{"skill_id":"skill-%d"}`, turns-1))}}, nil
	})
	r, err := NewWithSkills(ctx, ws, rs, model, d, ss, associations, 1, 3)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.RunNext(ctx); err != nil {
		t.Fatal(err)
	}
}

// TestSkillsDenyUnapprovedAndOutOfScope exercises both trigger types without executing tools.
func TestSkillsDenyUnapprovedAndOutOfScope(t *testing.T) {
	for _, mode := range []string{"unapproved", "unapproved-related", "out-of-scope", "unknown-skill", "missing-skill", "extra-argument", "revoked", "stopped"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			executions := 0
			ws, rs, ss, d, a := skillFixture(t, func(context.Context, string, toolpolicy.Tool, []byte) (string, error) {
				executions++
				return "", nil
			})
			if err := ss.SeedBundle(ctx, []skills.CoreSkill{{ID: "other", Version: "1", Text: "stored but not eligible"}}); err != nil {
				t.Fatal(err)
			}
			if mode == "missing-skill" {
				a.ID = "missing"
			}
			if mode != "unapproved" && mode != "unapproved-related" {
				if err := d.Approve(a.Binding.Tool); err != nil {
					t.Fatal(err)
				}
			}
			scope := []string{"search"}
			if mode == "out-of-scope" {
				scope = nil
			}
			w, err := ws.Create(ctx, workers.Definition{Goal: "work", Model: "test", Tools: scope, MaxToolCalls: 3, MaxSeconds: 10})
			if err != nil {
				t.Fatal(err)
			}
			model := modelFunc(func(context.Context, Request) (Turn, error) {
				args := `{"skill_id":"research"}`
				switch mode {
				case "unknown-skill":
					args = `{"skill_id":"other"}`
				case "missing-skill":
					args = `{"skill_id":"missing"}`
				case "extra-argument":
					args = `{"skill_id":"research","tool":"search"}`
				case "stopped":
					if err := ws.RequestStop(ctx, w.ID); err != nil {
						t.Fatal(err)
					}
				}
				name := LoadSkillTool
				if mode == "unapproved-related" {
					name, args = "search", `{}`
				}
				return Turn{Call: &ToolCall{Name: name, Arguments: []byte(args)}}, nil
			})
			r, err := NewWithSkills(ctx, ws, rs, model, d, ss, []SkillAssociation{a}, 1, 3)
			if err != nil {
				t.Fatal(err)
			}
			if mode == "revoked" {
				d.Revoke(a.Binding.Tool)
			}
			if _, err := r.RunNext(ctx); err == nil {
				t.Fatal("ineligible load succeeded")
			}
			if executions != 0 {
				t.Fatal("load invoked external executor")
			}
		})
	}
}

// TestActiveSkillsDisappearAfterRevocation rechecks authorization before every model request.
func TestActiveSkillsDisappearAfterRevocation(t *testing.T) {
	ctx := context.Background()
	var d *tooldispatch.Dispatcher
	var a SkillAssociation
	ws, rs, ss, dispatcher, association := skillFixture(t, func(context.Context, string, toolpolicy.Tool, []byte) (string, error) {
		t.Fatal("explicit load invoked executor")
		return "", nil
	})
	d, a = dispatcher, association
	if err := d.Approve(a.Binding.Tool); err != nil {
		t.Fatal(err)
	}
	createWorker(t, ws, 3, 10)
	turns := 0
	model := modelFunc(func(_ context.Context, req Request) (Turn, error) {
		turns++
		switch turns {
		case 1:
			return Turn{Call: &ToolCall{Name: LoadSkillTool, Arguments: []byte(`{"skill_id":"research"}`)}}, nil
		case 2:
			if len(req.Skills) != 1 {
				t.Fatal("skill not loaded")
			}
			return Turn{Complete: &Completion{Output: "done", Summary: "done"}}, nil
		}
		t.Fatal("revoked explicit load reached another model request")
		return Turn{}, nil
	})
	r, err := NewWithSkills(ctx, ws, rs, model, d, ss, []SkillAssociation{a}, 1, 4)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.RunNext(ctx); err != nil {
		t.Fatal(err)
	}
	d.Revoke(a.Binding.Tool)
	// Also check removal at request assembly, without initiating another trigger.
	claimed, err := ws.Create(ctx, workers.Definition{Goal: "work", Model: "test", Tools: []string{"search"}, MaxToolCalls: 2, MaxSeconds: 10})
	if err != nil {
		t.Fatal(err)
	}
	current, err := ws.ClaimNext(ctx)
	if err != nil || current.ID != claimed.ID {
		t.Fatal(err)
	}
	skill, err := ss.Get(ctx, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	state := skillContext{active: []skills.Skill{skill}, evicted: []SkillPlaceholder{{ID: a.ID, ReloadTool: LoadSkillTool}}}
	if index, err := r.eligibleSkills(ctx, claimed.ID, &state, 100); err != nil || len(state.active) != 0 ||
		len(state.evicted) != 0 || len(index) != 0 {
		t.Fatalf("revoked skill exposure retained: %#v, %#v, %v", state, index, err)
	}
}

// TestSkillAssociationConstructionRejectsAmbiguity fails closed on changed bindings and mixed stores.
func TestSkillAssociationConstructionRejectsAmbiguity(t *testing.T) {
	ctx := context.Background()
	ws, rs, ss, d, a := skillFixture(t, func(context.Context, string, toolpolicy.Tool, []byte) (string, error) { return "", nil })
	model := modelFunc(func(context.Context, Request) (Turn, error) { return Turn{}, nil })
	changed := a
	changed.Binding.Tool.Version = "2"
	changedDefinition := a
	changedDefinition.Binding.Tool.Definition = json.RawMessage(`{"inputSchema":{"type":"array"}}`)
	for _, associations := range [][]SkillAssociation{{changed}, {changedDefinition}, {a, a}, {{ID: " research", Binding: a.Binding}}} {
		if _, err := NewWithSkills(ctx, ws, rs, model, d, ss, associations, 1, 3); err == nil {
			t.Fatal("invalid associations accepted")
		}
	}
	other, err := skills.Open(ctx, filepath.Join(t.TempDir(), "other.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if _, err := NewWithSkills(ctx, ws, rs, model, d, other, []SkillAssociation{a}, 1, 3); err == nil {
		t.Fatal("different skill database accepted")
	}
	reserved := a.Binding
	reserved.Name = LoadSkillTool
	reservedDispatcher, err := tooldispatch.New(ws, skillExecutor(func(context.Context, string, toolpolicy.Tool, []byte) (string, error) { return "", nil }), []tooldispatch.Binding{reserved})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewWithSkills(ctx, ws, rs, model, reservedDispatcher, ss, nil, 1, 3); err == nil {
		t.Fatal("external alias may shadow core operation")
	}
}

// TestSkillsPruneAndReload keeps transcript intact and reloads only on a fresh trigger.
func TestSkillsPruneAndReload(t *testing.T) {
	ctx := context.Background()
	ws, rs, ss, d, a := skillFixture(t, func(context.Context, string, toolpolicy.Tool, []byte) (string, error) { return "", nil })
	if err := d.Approve(a.Binding.Tool); err != nil {
		t.Fatal(err)
	}
	w, err := createAndClaimSkillWorker(ctx, ws)
	if err != nil {
		t.Fatal(err)
	}
	r, err := NewWithSkills(ctx, ws, rs, modelFunc(func(context.Context, Request) (Turn, error) { return Turn{}, nil }), d, ss, []SkillAssociation{a}, 1, 3)
	if err != nil {
		t.Fatal(err)
	}
	old := skills.Skill{Core: skills.CoreSkill{ID: "old", Text: strings.Repeat("x", skills.MaxCoreBytes)}}
	state := skillContext{active: []skills.Skill{old}}
	historyBytes := maxHistoryBytes * 75 / 100
	if err := r.activate(ctx, a.ID, &state, historyBytes); err != nil {
		t.Fatal(err)
	}
	if len(state.active) != 1 || state.active[0].Core.ID != a.ID || len(state.evicted) != 1 {
		t.Fatalf("pruning lost replacement marker: %#v", state)
	}
	state.pending = nil
	if err := r.pruneSkills(&state, maxHistoryBytes*81/100, ""); err != nil {
		t.Fatal(err)
	}
	if len(state.active) != 0 || len(state.evicted) != 2 {
		t.Fatal("pruning retained skill")
	}
	if err := r.activate(ctx, a.ID, &state, 100); err != nil || len(state.active) != 1 || len(state.evicted) != 1 {
		t.Fatalf("fresh reload: %#v %v", state, err)
	}
	before := state.active[0]
	if err := r.activate(ctx, a.ID, &state, maxHistoryBytes); !errors.Is(err, ErrLimited) || state.active[0] != before {
		t.Fatal("over-budget load changed active text")
	}
	stored, err := ss.Get(ctx, a.ID)
	if err != nil || stored.Preferences != "user preference" || stored.Core.Text != "trusted core" {
		t.Fatal("pruning changed durable skill data")
	}
	markers := skillContext{evicted: []SkillPlaceholder{{ID: a.ID, ReloadTool: LoadSkillTool}}}
	index := []SkillIndexEntry{{ID: a.ID, Tool: a.Binding.Name}}
	historyBytes = maxHistoryBytes - SkillMetadataBytes(index, markers.evicted) + 1
	if _, err := r.eligibleSkills(ctx, w.ID, &markers, historyBytes); !errors.Is(err, ErrLimited) || len(markers.evicted) != 1 {
		t.Fatalf("over-budget marker was silently discarded: %#v %v", markers, err)
	}
}

// TestSkillIndexFiltersPolicyAndScope exposes only available, approved, scoped associations.
func TestSkillIndexFiltersPolicyAndScope(t *testing.T) {
	ctx := context.Background()
	ws, rs, ss, _, a := skillFixture(t, func(context.Context, string, toolpolicy.Tool, []byte) (string, error) {
		t.Fatal("index discovery executed a tool")
		return "", nil
	})
	private, unapproved := a.Binding, a.Binding
	private.Name, private.Tool.Name = "write", "write"
	unapproved.Name, unapproved.Tool.Name = "fetch", "fetch"
	d, err := tooldispatch.New(ws, skillExecutor(func(context.Context, string, toolpolicy.Tool, []byte) (string, error) {
		t.Fatal("index discovery dispatched")
		return "", nil
	}), []tooldispatch.Binding{a.Binding, private, unapproved})
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range []toolpolicy.Tool{a.Binding.Tool, private.Tool} {
		if err := d.Approve(tool); err != nil {
			t.Fatal(err)
		}
	}
	if err := ss.SeedBundle(ctx, []skills.CoreSkill{
		{ID: "private", Version: "1", Text: "private core"},
		{ID: "unapproved", Version: "1", Text: "unapproved core"},
		{ID: "unassociated", Version: "1", Text: "unassociated core"},
	}); err != nil {
		t.Fatal(err)
	}
	w, err := ws.Create(ctx, workers.Definition{Goal: "work", Model: "test", Tools: []string{"search", "fetch"}, MaxToolCalls: 1, MaxSeconds: 10})
	if err != nil {
		t.Fatal(err)
	}
	model := modelFunc(func(_ context.Context, req Request) (Turn, error) {
		if len(req.SkillIndex) != 1 || req.SkillIndex[0] != (SkillIndexEntry{ID: a.ID, Tool: "search"}) ||
			len(req.Skills) != 0 || len(req.SkillPlaceholders) != 0 {
			t.Fatalf("index exposed unauthorized data or loaded instructions: %#v", req)
		}
		return Turn{Complete: &Completion{Output: "done", Summary: "done"}}, nil
	})
	r, err := NewWithSkills(ctx, ws, rs, model, d, ss, []SkillAssociation{
		a, {ID: "private", Binding: private}, {ID: "unapproved", Binding: unapproved},
		{ID: "missing", Binding: a.Binding},
	}, 1, 3)
	if err != nil {
		t.Fatal(err)
	}
	if id, err := r.RunNext(ctx); err != nil || id != w.ID {
		t.Fatalf("indexed run: %s %v", id, err)
	}
}

// TestSkillPlaceholdersFollowLiveScope removes markers and IDs when scope or approval changes.
func TestSkillPlaceholdersFollowLiveScope(t *testing.T) {
	ctx := context.Background()
	ws, rs, ss, d, a := skillFixture(t, func(context.Context, string, toolpolicy.Tool, []byte) (string, error) { return "", nil })
	if err := d.Approve(a.Binding.Tool); err != nil {
		t.Fatal(err)
	}
	w, err := createAndClaimSkillWorker(ctx, ws)
	if err != nil {
		t.Fatal(err)
	}
	r, err := NewWithSkills(ctx, ws, rs, modelFunc(func(context.Context, Request) (Turn, error) { return Turn{}, nil }), d, ss, []SkillAssociation{a}, 1, 3)
	if err != nil {
		t.Fatal(err)
	}
	state := skillContext{evicted: []SkillPlaceholder{{ID: a.ID, ReloadTool: LoadSkillTool}}}
	index, err := r.eligibleSkills(ctx, w.ID, &state, 100)
	if err != nil || len(index) != 1 || len(state.evicted) != 1 {
		t.Fatalf("eligible marker missing: %#v %#v %v", index, state, err)
	}
	other, err := ws.Create(ctx, workers.Definition{Goal: "work", Model: "test", MaxToolCalls: 1, MaxSeconds: 10})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ws.ClaimNext(ctx); err != nil {
		t.Fatal(err)
	}
	index, err = r.eligibleSkills(ctx, other.ID, &state, 100)
	if err != nil || len(index) != 0 || len(state.evicted) != 0 {
		t.Fatalf("out-of-scope marker exposed: %#v %#v %v", index, state, err)
	}
	state.evicted = []SkillPlaceholder{{ID: a.ID, ReloadTool: LoadSkillTool}}
	d.Revoke(a.Binding.Tool)
	index, err = r.eligibleSkills(ctx, w.ID, &state, 100)
	if err != nil || len(index) != 0 || len(state.evicted) != 0 {
		t.Fatalf("revoked marker exposed: %#v %#v %v", index, state, err)
	}
}

// TestLoadedSkillSurvivesItsPairedResult returns a limit instead of silently evicting an unseen load.
func TestLoadedSkillSurvivesItsPairedResult(t *testing.T) {
	for _, related := range []bool{false, true} {
		for _, slack := range []int{1, 512} {
			t.Run(fmt.Sprintf("related=%t/slack=%d", related, slack), func(t *testing.T) {
				ctx := context.Background()
				ws, rs, ss, d, a := skillFixture(t, func(context.Context, string, toolpolicy.Tool, []byte) (string, error) {
					return "small local result", nil
				})
				if err := d.Approve(a.Binding.Tool); err != nil {
					t.Fatal(err)
				}
				core := skills.CoreSkill{ID: a.ID, Version: "1", Text: strings.Repeat("x", 4096)}
				if err := ss.SeedBundle(ctx, []skills.CoreSkill{core}); err != nil {
					t.Fatal(err)
				}
				stored, err := ss.Get(ctx, a.ID)
				if err != nil {
					t.Fatal(err)
				}
				w := createWorker(t, ws, 2, 10)
				index := []SkillIndexEntry{{ID: a.ID, Tool: a.Binding.Name}}
				guidanceBytes := maxHistoryBytes - len(w.Definition.Goal) - len(w.Definition.Instructions) -
					SkillMetadataBytes(index, nil) - skillBytes(stored) - slack
				for guidanceBytes > 0 {
					size := min(guidanceBytes, 8192)
					if _, err := ws.AddGuidance(ctx, w.ID, strings.Repeat("g", size)); err != nil {
						t.Fatal(err)
					}
					guidanceBytes -= size
				}
				turns := 0
				model := modelFunc(func(_ context.Context, req Request) (Turn, error) {
					turns++
					if turns == 1 {
						name, args := LoadSkillTool, `{"skill_id":"research"}`
						if related {
							name, args = "search", `{}`
						}
						return Turn{Call: &ToolCall{ToolCallID: "provider-load", Name: name, Arguments: []byte(args)}}, nil
					}
					if len(req.Skills) != 1 || req.Skills[0].Core.ID != a.ID || len(req.SkillPlaceholders) != 0 {
						t.Fatalf("successful load silently evicted before delivery: %#v", req)
					}
					return Turn{Complete: &Completion{Output: "done", Summary: "done"}}, nil
				})
				r, err := NewWithSkills(ctx, ws, rs, model, d, ss, []SkillAssociation{a}, 1, 3)
				if err != nil {
					t.Fatal(err)
				}
				_, runErr := r.RunNext(ctx)
				current, err := ws.Get(ctx, w.ID)
				if err != nil {
					t.Fatal(err)
				}
				if slack == 1 {
					if !errors.Is(runErr, ErrLimited) || current.Status != workers.LimitReached ||
						current.Reason != workers.ContextLimit || turns != 1 {
						t.Fatalf("over-budget paired result: %v %#v turns=%d", runErr, current, turns)
					}
				} else if runErr != nil || current.Status != workers.Completed || turns != 2 {
					t.Fatalf("fitting paired result: %v %#v turns=%d", runErr, current, turns)
				}
			})
		}
	}
}

// createAndClaimSkillWorker supplies a running scoped worker for loading checks.
func createAndClaimSkillWorker(ctx context.Context, ws *workers.Store) (workers.Worker, error) {
	_, err := ws.Create(ctx, workers.Definition{Goal: "work", Model: "test", Tools: []string{"search"}, MaxToolCalls: 3, MaxSeconds: 10})
	if err != nil {
		return workers.Worker{}, err
	}
	return ws.ClaimNext(ctx)
}

// TestToolWithoutSkillStillRuns checks a tool whose associated skill does not exist (a plugin that
// ships no skill, such as a file account) is called normally instead of failing the worker.
func TestToolWithoutSkillStillRuns(t *testing.T) {
	ctx := context.Background()
	executions := 0
	ws, rs, ss, d, a := skillFixture(t, func(context.Context, string, toolpolicy.Tool, []byte) (string, error) {
		executions++
		return "local result", nil
	})
	if err := d.Approve(a.Binding.Tool); err != nil {
		t.Fatal(err)
	}
	a.ID = "no-such-skill"
	createWorker(t, ws, 4, 10)
	turns := 0
	model := modelFunc(func(context.Context, Request) (Turn, error) {
		turns++
		if turns == 1 {
			return Turn{Call: &ToolCall{Name: "search", Arguments: []byte(`{}`)}}, nil
		}
		return Turn{Complete: &Completion{Output: "done", Summary: "done"}}, nil
	})
	r, err := NewWithSkills(ctx, ws, rs, model, d, ss, []SkillAssociation{a}, 1, 4)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.RunNext(ctx); err != nil {
		t.Fatal(err)
	}
	if executions != 1 {
		t.Fatalf("executions = %d, want 1", executions)
	}
}
