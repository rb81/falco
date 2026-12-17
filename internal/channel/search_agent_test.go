// Tests the chat agent's `search` tool with the real mail adapter behind its
// email area: it runs a scripted chat through the orchestrator loop and reads
// the tool's answer, so the proof covers the whole path the agent uses.
package channel

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"falco/internal/inbox"
	"falco/internal/orchestrator"
	"falco/internal/results"
	"falco/internal/runner"
	"falco/internal/storage"
	"falco/internal/workers"
)

// idleModel and idleTools stand in for workers, which these tests never run.
type idleModel struct{}

func (idleModel) Next(context.Context, runner.Request) (runner.Turn, error) {
	return runner.Turn{}, errors.New("unexpected worker run")
}

type idleTools struct{}

func (idleTools) Call(context.Context, string, string, []byte) (string, error) {
	return "", errors.New("unexpected tool call")
}

// scriptedChat calls `search` once with the arguments, then answers.
type scriptedChat struct {
	args string
	got  *string
}

// Next asks for the search first and records its answer on the second call.
func (s scriptedChat) Next(_ context.Context, req orchestrator.ConversationRequest) (orchestrator.ConversationTurn, error) {
	for _, m := range req.Messages {
		if m.Kind == "tool" && m.Name == "search" {
			*s.got = m.Content
			return orchestrator.ConversationTurn{Answer: "done"}, nil
		}
	}
	return orchestrator.ConversationTurn{Call: &orchestrator.ConversationCall{Name: "search", Arguments: []byte(s.args)}}, nil
}

// agentSearch runs the `search` tool as the chat agent would, with the
// fixture's mail adapter as its mail source, and decodes the answer.
func agentSearch(t *testing.T, f *inboxFixture, args string) orchestrator.SearchOutput {
	t.Helper()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "chat.db")
	ws, err := workers.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ws.Close() })
	rs, err := results.Open(ctx, path, results.Limits{ChunkBytes: 128, MaxBytes: 1024})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rs.Close() })
	run, err := runner.New(ctx, ws, rs, idleModel{}, idleTools{}, 1, 3)
	if err != nil {
		t.Fatal(err)
	}
	gateway, err := orchestrator.New(ctx, ws, rs, run, orchestrator.Limits{MaxToolCalls: 20, MaxSeconds: 600})
	if err != nil {
		t.Fatal(err)
	}
	db, err := storage.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	var raw string
	loop, err := orchestrator.NewLoop(ctx, db, gateway, scriptedChat{args, &raw},
		orchestrator.LoopConfig{MaxModelCalls: 10, MaxToolCalls: 5, MaxSeconds: 5, MaxMessages: 100, MaxContextBytes: 32768, LoopThreshold: 3},
		orchestrator.WithMailSearch(f.client))
	if err != nil {
		t.Fatal(err)
	}
	id, err := inbox.CreateConversation(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := inbox.Send(ctx, db, inbox.Conversation(id), "look"); err != nil {
		t.Fatal(err)
	}
	if _, err := loop.Run(ctx, id); err != nil {
		t.Fatal(err)
	}
	var out orchestrator.SearchOutput
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatalf("answer %q: %v", raw, err)
	}
	return out
}

// hasArea reports whether an answer searched or returned hits from the area.
func hasArea(out orchestrator.SearchOutput, area string) bool {
	for _, s := range out.Searched {
		if s.Area == area {
			return true
		}
	}
	for _, h := range out.Hits {
		if h.Area == area {
			return true
		}
	}
	return false
}

// TestAgentSearchEmailShowsAcceptedMailOnly checks the agent finds accepted mail
// with the id for get_message, and never finds quarantined, unapproved or
// rejected mail, however it asks.
func TestAgentSearchEmailShowsAcceptedMailOnly(t *testing.T) {
	ctx := context.Background()
	f := mailFixture(t)
	out := f.agentSearchOne(t, "pangolin")
	if len(out.Hits) != 1 || out.Hits[0].Area != "email" || out.Hits[0].ID != "1" || !out.Hits[0].Untrusted {
		t.Fatalf("accepted mail: %#v", out.Hits)
	}
	for _, q := range []string{"narwhal", "axolotl", "malicious"} {
		for _, args := range []string{`{"query":"` + q + `","limit":10}`, `{"query":"` + q + `","areas":["email"],"limit":10}`} {
			if out := agentSearch(t, f, args); len(out.Hits) != 0 {
				t.Fatalf("%s: quarantined mail found: %#v", args, out.Hits)
			}
		}
	}
	if err := f.client.Discard(ctx, 2); err != nil {
		t.Fatal(err)
	}
	if out := f.agentSearchOne(t, "narwhal"); len(out.Hits) != 0 {
		t.Fatalf("rejected mail found: %#v", out.Hits)
	}
}

// TestAgentSearchEmailAreaHiddenWhenNotAllowed checks that when the account is
// off or its read tool is withdrawn, the area is silently absent: not searched,
// not reported, no hits, even when the agent names it.
func TestAgentSearchEmailAreaHiddenWhenNotAllowed(t *testing.T) {
	ctx := context.Background()
	f := mailFixture(t)
	if out := f.agentSearchOne(t, "pangolin"); !hasArea(out, "email") {
		t.Fatalf("email should be searched first: %#v", out)
	}
	if _, err := f.policy.RevokeTool(ctx, "mail", OpGetMessage); err != nil {
		t.Fatal(err)
	}
	for _, args := range []string{`{"query":"pangolin","limit":10}`, `{"query":"pangolin","areas":["email"],"limit":10}`} {
		out := agentSearch(t, f, args)
		if hasArea(out, "email") || strings.Contains(strings.Join(out.NotCovered, " "), "email") {
			t.Fatalf("%s: email leaked: %#v", args, out)
		}
	}
}

// TestAgentSearchEmailAreaHiddenWhenDisabled checks a disabled account is
// silently absent from the agent's search.
func TestAgentSearchEmailAreaHiddenWhenDisabled(t *testing.T) {
	ctx := context.Background()
	f := mailFixture(t)
	if err := f.store.SetEnabled(ctx, "mail", false); err != nil {
		t.Fatal(err)
	}
	if out := f.agentSearchOne(t, "pangolin"); hasArea(out, "email") {
		t.Fatalf("disabled account searched: %#v", out)
	}
}

// agentSearchOne searches every area for a single word.
func (f *inboxFixture) agentSearchOne(t *testing.T, word string) orchestrator.SearchOutput {
	t.Helper()
	return agentSearch(t, f, `{"query":"`+word+`","limit":10}`)
}
