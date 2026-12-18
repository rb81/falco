// This test connects the unified chat search to the real embedding service.
package orchestrator

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"falco/internal/embed"
	"falco/internal/inbox"
)

// chatTestEngine is unused because the test selects the stub provider.
type chatTestEngine struct{}

// Embed implements the engine interface without a local model.
func (chatTestEngine) Embed(context.Context, []string) ([][]float32, error) { return nil, nil }

// SetThreads satisfies the engine interface.
func (chatTestEngine) SetThreads(int) {}

// SetModel satisfies the engine interface.
func (chatTestEngine) SetModel(string, string) {}

// SetPooling satisfies the engine interface.
func (chatTestEngine) SetPooling(string) {}

// State reports an idle local engine.
func (chatTestEngine) State() (string, string) { return "off", "" }

// Stop satisfies the engine interface.
func (chatTestEngine) Stop() {}

// chatTestProvider maps invoice and pay to the same test vector.
type chatTestProvider struct{}

// Providers supplies the test provider.
func (chatTestProvider) Providers(context.Context) ([]embed.ProviderInfo, error) { return nil, nil }

// Models supplies the test model.
func (chatTestProvider) Models(context.Context, string) ([]string, error) { return nil, nil }

// Embed returns deterministic vectors without making a network request.
func (chatTestProvider) Embed(_ context.Context, _, _ string, texts []string) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for i, text := range texts {
		if strings.Contains(text, "invoice") || strings.Contains(text, "pay") {
			out[i] = []float32{1, 0.01}
		} else {
			out[i] = []float32{0.01, 1}
		}
	}
	return out, nil
}

// TestUnifiedChatSearchWithEmbeddings verifies a semantic-only chat match.
func TestUnifiedChatSearchWithEmbeddings(t *testing.T) {
	ctx := context.Background()
	f := newSearchFixture(t)
	res, err := f.loop.db.Exec(`INSERT INTO conversation_turns(conversation_id,kind,content,created_at)
 VALUES(?,'assistant','invoice due tomorrow','d')`, f.conv)
	if err != nil {
		t.Fatal(err)
	}
	turn, _ := res.LastInsertId()
	if _, err := inbox.IndexChatsBatch(ctx, f.loop.db); err != nil {
		t.Fatal(err)
	}
	s := embed.New(f.loop.db, t.TempDir(), chatTestEngine{})
	s.SetProvider(chatTestProvider{})
	if _, err := s.TestProvider(ctx, "test", "model"); err != nil {
		t.Fatal(err)
	}
	provider := embed.ProviderInference
	if _, err := s.Configure(ctx, embed.Update{Provider: &provider, Choice: &embed.ProviderChoice{Instance: "test", Model: "model", Consent: true}}); err != nil {
		t.Fatal(err)
	}
	workerCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { s.Run(workerCtx); close(done) }()
	defer func() { cancel(); <-done }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		counts, err := s.Counts(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if counts.Pending == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("embedding queue did not drain")
		}
		time.Sleep(10 * time.Millisecond)
	}
	f.loop.gateway.search = s
	out := f.search(t, `{"query":"pay","areas":["this_chat"],"mode":"hybrid","limit":5}`)
	if len(out.Hits) == 0 || out.Hits[0].ID != fmt.Sprint(turn) || out.Searched[0].Mode != embed.ModeHybrid {
		t.Fatalf("semantic chat result: %+v", out)
	}
}
