// This test enforces a hard requirement: workers never receive the user's
// personality, general instructions or workspace instructions. It stores all
// three in the same database the worker runs against and checks that none of
// the text reaches the provider in a worker request, while the same text does
// reach it in a chat agent request (so the check can detect a leak).
package inference

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"falco/internal/inbox"
	"falco/internal/instructions"
	"falco/internal/orchestrator"
	"falco/internal/runner"
	"falco/internal/workers"
	"falco/internal/workspaces"
)

// TestWorkersNeverReceiveUserInstructions runs the worker model, in agent and
// one-shot mode, with all instruction text stored in the database.
func TestWorkersNeverReceiveUserInstructions(t *testing.T) {
	ctx := context.Background()
	e := newEnv(t)
	secrets := map[string]string{"personality": "PERSONALITY-MARKER-1", "general": "GENERAL-MARKER-2", "workspace": "WORKSPACE-MARKER-3"}
	store := instructions.New(e.db)
	if err := store.SetPersonality(ctx, secrets["personality"]); err != nil {
		t.Fatal(err)
	}
	if err := store.SetGeneralInstructions(ctx, secrets["general"]); err != nil {
		t.Fatal(err)
	}
	if err := store.SetProfile(ctx, instructions.Profile{Name: "AGENT-NAME-MARKER-4", Description: "AGENT-DESC-MARKER-5"}); err != nil {
		t.Fatal(err)
	}
	ws := workspaces.New(e.db)
	w, err := ws.Create(ctx, "Marked", secrets["workspace"])
	if err != nil {
		t.Fatal(err)
	}
	conv, err := inbox.CreateConversation(ctx, e.db)
	if err != nil {
		t.Fatal(err)
	}
	if err := ws.SetConversation(ctx, conv, w.ID); err != nil {
		t.Fatal(err)
	}
	markers := append(append([]string{}, "AGENT-NAME-MARKER-4", "AGENT-DESC-MARKER-5"), secrets["personality"], secrets["general"], secrets["workspace"])

	var mu sync.Mutex
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, string(raw))
		mu.Unlock()
		_, _ = io.WriteString(w, `{"choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"{\"output\":\"o\",\"summary\":\"s\"}"}}],"usage":{}}`)
	}))
	defer srv.Close()
	c := e.compat(t, "p1", srv.URL, false)

	brief := "BRIEF-MARKER written by the chat agent"
	request := runner.Request{Definition: workers.Definition{
		Goal: "do it", Instructions: brief, Model: "preset", MaxToolCalls: 2, MaxSeconds: 10,
	}}
	for _, oneShot := range []bool{false, true} {
		m, err := NewWorkerModel(c, ModelConfig{Model: "real", OneShot: oneShot, Context: func(context.Context) string { return "now" }})
		if err != nil {
			t.Fatal(err)
		}
		_, _ = m.Next(ctx, request) // the reply shape does not matter; only the request is checked
	}
	mu.Lock()
	workerBodies := append([]string{}, bodies...)
	bodies = nil
	mu.Unlock()
	if len(workerBodies) != 2 {
		t.Fatalf("expected two worker requests, got %d", len(workerBodies))
	}
	for i, body := range workerBodies {
		if !strings.Contains(body, brief) {
			t.Fatalf("request %d lacks the chat agent's brief", i)
		}
		for _, marker := range markers {
			if strings.Contains(body, marker) {
				t.Fatalf("request %d leaks %q to a worker", i, marker)
			}
		}
	}

	// Positive control: the chat agent request does carry the same text.
	chat, err := NewConversationModel(c, ModelConfig{Model: "real"})
	if err != nil {
		t.Fatal(err)
	}
	settings, _ := store.Get(ctx)
	workspaceText, _ := ws.InstructionsFor(ctx, conv)
	_, _ = chat.Next(ctx, orchestrator.ConversationRequest{
		UserInstructions: settings, WorkspaceInstructions: workspaceText,
		Messages: conversationRequest().Messages, Tools: conversationRequest().Tools,
	})
	mu.Lock()
	defer mu.Unlock()
	if len(bodies) != 1 {
		t.Fatalf("expected one chat request, got %d", len(bodies))
	}
	for _, marker := range []string{secrets["personality"], secrets["general"], secrets["workspace"]} {
		if !strings.Contains(bodies[0], marker) {
			t.Fatalf("chat request lacks %q, so this test could not detect a leak", marker)
		}
	}
}
