// This file tests that the "fast" voice reply depth lowers the model's
// thinking effort only for voice turns, never for typed chat turns.
package app

import (
	"context"
	"path/filepath"
	"testing"

	"falco/internal/inference"
	"falco/internal/orchestrator"
	"falco/internal/storage"
	"falco/internal/voice"
	"falco/internal/web"
)

// effortSpy is a stand-in conversation model that records the reasoning
// effort it was called with.
type effortSpy struct{ effort string }

// Next records the effort carried by the context and returns an empty turn.
func (e *effortSpy) Next(ctx context.Context, _ orchestrator.ConversationRequest) (orchestrator.ConversationTurn, error) {
	e.effort = inference.ReasoningEffort(ctx)
	return orchestrator.ConversationTurn{}, nil
}

// TestFastDepthOnlyAffectsVoiceTurns saves the "fast" depth and checks that a
// request with voice instructions gets low effort while a typed request
// (no voice instructions) gets none.
func TestFastDepthOnlyAffectsVoiceTurns(t *testing.T) {
	ctx := context.Background()
	db, err := storage.Open(ctx, filepath.Join(t.TempDir(), "falco.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	prefs := voice.NewPrefsStore(db)
	if err := prefs.Save(ctx, voice.Prefs{Speed: 1, ReplyDepth: voice.DepthFast}); err != nil {
		t.Fatal(err)
	}
	spy := &effortSpy{}
	m := &chatModel{inner: spy, hub: web.NewHub(), voice: &voiceHooks{prefs: prefs}}
	// Instructions long enough to leave no room for the tool listing, so the
	// test needs no tool store.
	full := orchestrator.ConversationRequest{}
	full.UserInstructions.GeneralInstructions = string(make([]byte, maxInstructionBytes))
	run := func(voiceText string) string {
		req := full
		req.VoiceInstructions = voiceText
		if _, err := m.Next(context.WithValue(ctx, convKey{}, "c1"), req); err != nil {
			t.Fatal(err)
		}
		return spy.effort
	}
	if got := run("speak"); got != "low" {
		t.Fatalf("voice turn effort = %q, want low", got)
	}
	if got := run(""); got != "" {
		t.Fatalf("typed turn effort = %q, want none", got)
	}
}
