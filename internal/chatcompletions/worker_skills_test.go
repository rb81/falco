// These tests run worker skill loading through the codec without external services.
package chatcompletions

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"falco/internal/results"
	"falco/internal/runner"
	"falco/internal/skills"
	"falco/internal/storage"
	"falco/internal/tooldispatch"
	"falco/internal/toolpolicy"
	"falco/internal/workers"
)

// workerCodecModel adapts a deterministic codec-backed model for integration tests.
type workerCodecModel func(context.Context, runner.Request) (runner.Turn, error)

// Next translates the test's request and response through the actual codec.
func (f workerCodecModel) Next(ctx context.Context, request runner.Request) (runner.Turn, error) {
	return f(ctx, request)
}

// workerCodecExecutor adapts a local executor for the real worker dispatcher.
type workerCodecExecutor func(context.Context, string, toolpolicy.Tool, []byte) (string, error)

// Execute delegates to the local test executor.
func (f workerCodecExecutor) Execute(ctx context.Context, id string, tool toolpolicy.Tool, args []byte) (string, error) {
	return f(ctx, id, tool, args)
}

// TestDefaultWorkerCodecPreservesExternalLoadSkillAlias keeps ordinary alias schemas and replay unchanged.
func TestDefaultWorkerCodecPreservesExternalLoadSkillAlias(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "default-worker-codec.db")
	ws, err := workers.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()
	rs, err := results.Open(ctx, path, results.Limits{ChunkBytes: 256, MaxBytes: 1024})
	if err != nil {
		t.Fatal(err)
	}
	defer rs.Close()
	binding := tooldispatch.Binding{Name: runner.LoadSkillTool, Tool: toolpolicy.Tool{
		ServerID: "local-test", Name: "external-query", Version: "1",
		Definition: json.RawMessage(`{"inputSchema":{"type":"object","properties":{"query":{"type":"string"}},"required":["query"]}}`),
	}}
	executions := 0
	d, err := tooldispatch.New(ws, workerCodecExecutor(func(_ context.Context, _ string, tool toolpolicy.Tool, args []byte) (string, error) {
		executions++
		if tool.Name != "external-query" || string(args) != `{"query":"value"}` {
			return "", errors.New("ordinary external alias was treated as a core skill operation")
		}
		return "external result", nil
	}), []tooldispatch.Binding{binding})
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Approve(binding.Tool); err != nil {
		t.Fatal(err)
	}
	w, err := ws.Create(ctx, workers.Definition{
		Goal: "work", Model: "local-model", Tools: []string{runner.LoadSkillTool}, MaxToolCalls: 1, MaxSeconds: 10,
	})
	if err != nil {
		t.Fatal(err)
	}
	turns := 0
	model := workerCodecModel(func(_ context.Context, request runner.Request) (runner.Turn, error) {
		turns++
		encoded, err := EncodeWorker(request)
		if err != nil {
			return runner.Turn{}, err
		}
		var body chatRequest
		if err := json.Unmarshal(encoded, &body); err != nil {
			return runner.Turn{}, err
		}
		if request.CoreSkillLoading || len(request.SkillIndex) != 0 || len(request.Skills) != 0 || len(request.SkillPlaceholders) != 0 ||
			(len(body.Tools) != 3 && !request.WrapUp) || (len(body.Tools) == 3 && string(body.Tools[0].Function.Parameters) != `{"type":"object","additionalProperties":true}`) {
			return runner.Turn{}, errors.New("default external alias acquired core skill metadata or schema")
		}
		if turns == 1 {
			return DecodeWorkerResponse([]byte(`{"choices":[{"index":0,"finish_reason":"tool_calls","message":{"role":"assistant","tool_calls":[{"id":"external-call","type":"function","function":{"name":"load_skill","arguments":"{\"query\":\"value\"}"}}]}}]}`), request.Definition.Tools)
		}
		if turns != 2 || len(request.Messages) != 1 || request.Messages[0].Arguments != `{"query":"value"}` ||
			request.Messages[0].ToolCallID != "external-call" || request.Messages[0].Text != "external result" {
			return runner.Turn{}, errors.New("external alias replay lost its arguments or result")
		}
		return DecodeWorkerResponse([]byte(`{"choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"{\"output\":\"done\",\"summary\":\"done\"}"}}]}`), request.Definition.Tools)
	})
	run, err := runner.New(ctx, ws, rs, model, d, 1, 3)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := run.RunNext(ctx); err != nil {
		t.Fatal(err)
	}
	finished, err := ws.Get(ctx, w.ID)
	if err != nil || finished.Status != workers.Completed || turns != 2 || executions != 1 {
		t.Fatalf("default external alias changed behavior: %#v turns=%d executions=%d %v", finished, turns, executions, err)
	}
}

// TestWorkerCodecContinuesAfterLastSkillRevocation preserves historical pairs without enabling new loads.
func TestWorkerCodecContinuesAfterLastSkillRevocation(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	path := filepath.Join(t.TempDir(), "worker-codec.db")
	ws, err := workers.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()
	rs, err := results.Open(ctx, path, results.Limits{ChunkBytes: 256, MaxBytes: 1024})
	if err != nil {
		t.Fatal(err)
	}
	defer rs.Close()
	ss, err := skills.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()
	if err := ss.SeedBundle(ctx, []skills.CoreSkill{{ID: "research", Version: "1", Text: "trusted research core"}}); err != nil {
		t.Fatal(err)
	}
	db, err := storage.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(ctx, `CREATE TABLE test_revocation_barrier(value INTEGER)`); err != nil {
		t.Fatal(err)
	}
	search := tooldispatch.Binding{Name: "search", Tool: toolpolicy.Tool{
		ServerID: "local-test", Name: "search", Version: "1", Definition: json.RawMessage(`{"inputSchema":{"type":"object"}}`),
	}}
	tick := search
	tick.Name, tick.Tool.Name = "tick", "tick"
	barriers := make(chan *sql.Tx, 1)
	d, err := tooldispatch.New(ws, workerCodecExecutor(func(ctx context.Context, _ string, tool toolpolicy.Tool, _ []byte) (string, error) {
		if tool.Name != "tick" {
			return "", errors.New("explicit skill load unexpectedly executed an external tool")
		}
		// Hold result persistence, not dispatcher admission, so revocation can finish
		// deterministically before the runner constructs its next model request.
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return "", err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO test_revocation_barrier VALUES(1)`); err != nil {
			_ = tx.Rollback()
			return "", err
		}
		barriers <- tx
		return "local tick result", nil
	}), []tooldispatch.Binding{search, tick})
	if err != nil {
		t.Fatal(err)
	}
	for _, binding := range []tooldispatch.Binding{search, tick} {
		if err := d.Approve(binding.Tool); err != nil {
			t.Fatal(err)
		}
	}
	worker, err := ws.Create(ctx, workers.Definition{
		Goal: "work", Model: "local-model", Tools: []string{"search", "tick"}, MaxToolCalls: 3, MaxSeconds: 15,
	})
	if err != nil {
		t.Fatal(err)
	}
	turns := 0
	model := workerCodecModel(func(_ context.Context, request runner.Request) (runner.Turn, error) {
		turns++
		if !request.CoreSkillLoading {
			return runner.Turn{}, errors.New("opted-in runner lost core operation provenance")
		}
		encoded, err := EncodeWorker(request)
		if err != nil {
			return runner.Turn{}, err
		}
		switch turns {
		case 1:
			if len(request.SkillIndex) != 1 || len(request.Skills) != 0 {
				return runner.Turn{}, errors.New("initial authorized index is incorrect")
			}
			return DecodeWorkerResponse([]byte(`{"choices":[{"index":0,"finish_reason":"tool_calls","message":{"role":"assistant","tool_calls":[{"id":"provider-load","type":"function","function":{"name":"load_skill","arguments":"{\"skill_id\":\"research\"}"}}]}}]}`), request.Definition.Tools)
		case 2:
			if len(request.Skills) != 1 || request.Skills[0].Core.ID != "research" {
				return runner.Turn{}, errors.New("loaded skill was not delivered")
			}
			return DecodeWorkerResponse([]byte(`{"choices":[{"index":0,"finish_reason":"tool_calls","message":{"role":"assistant","tool_calls":[{"id":"provider-tick","type":"function","function":{"name":"tick","arguments":"{}"}}]}}]}`), request.Definition.Tools)
		case 3:
			if len(request.SkillIndex) != 0 || len(request.Skills) != 0 || len(request.SkillPlaceholders) != 0 ||
				slices.Contains(request.Definition.Tools, runner.LoadSkillTool) {
				return runner.Turn{}, errors.New("revoked skill or new load availability survived")
			}
			var body chatRequest
			if err := json.Unmarshal(encoded, &body); err != nil {
				return runner.Turn{}, err
			}
			for _, tool := range body.Tools {
				if tool.Function.Name == runner.LoadSkillTool {
					return runner.Turn{}, errors.New("historical replay advertised a new load")
				}
			}
			var calls, responses int
			for _, message := range body.Messages {
				for _, call := range message.ToolCalls {
					if call.Function.Name == runner.LoadSkillTool && call.ID == "provider-load" {
						calls++
					}
				}
				if message.Role == "tool" && message.ToolCallID == "provider-load" {
					responses++
				}
			}
			if calls != 1 || responses != 1 {
				return runner.Turn{}, errors.New("historical load pair was lost or duplicated")
			}
			_, err := DecodeWorkerResponse([]byte(`{"choices":[{"index":0,"finish_reason":"tool_calls","message":{"role":"assistant","tool_calls":[{"id":"new-load","type":"function","function":{"name":"load_skill","arguments":"{\"skill_id\":\"research\"}"}}]}}]}`), request.Definition.Tools)
			if !errors.Is(err, ErrUnsupportedResponse) {
				return runner.Turn{}, errors.New("historical replay authorized a new load")
			}
			return DecodeWorkerResponse([]byte(`{"choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"{\"output\":\"done\",\"summary\":\"done\"}"}}]}`), request.Definition.Tools)
		default:
			return runner.Turn{}, errors.New("unexpected model turn")
		}
	})
	run, err := runner.NewWithSkills(ctx, ws, rs, model, d, ss,
		[]runner.SkillAssociation{{ID: "research", Binding: search}}, 1, 3)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := run.RunNext(ctx)
		done <- err
	}()
	select {
	case tx := <-barriers:
		defer tx.Rollback()
		if !d.Revoke(search.Tool) {
			t.Error("last skill approval was not revoked")
		}
		if err := tx.Rollback(); err != nil {
			t.Fatal(err)
		}
	case err := <-done:
		t.Fatalf("worker exited before revocation: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	finished, err := ws.Get(ctx, worker.ID)
	if err != nil || finished.Status != workers.Completed || turns != 3 {
		t.Fatalf("worker did not continue after revocation: %#v turns=%d %v", finished, turns, err)
	}
}
