// This file connects voice mode to the chat reply. While a conversation is in
// voice mode the chat agent starts its reply with a spoken block. The tap
// here reads the streamed text, hides the markers from the snapshots and the
// stored message, and sends the spoken part to the browser as a "speech"
// event with its sentence chunks. The spoken part is not kept as a separate
// visible line: the written answer that follows normally says the same, so
// showing both would repeat it, and a reply without a block still reads as one
// message. If the model leaves the block out, the first sentences of the
// written answer are spoken instead.
package app

import (
	"context"
	"encoding/json"
	"time"

	"falco/internal/orchestrator"
	"falco/internal/redact"
	"falco/internal/voice"
	"falco/internal/web"
)

// speechTimeout bounds preparing and publishing one spoken part.
const speechTimeout = 5 * time.Second

// voiceHooks is what the chat model needs from the voice package.
type voiceHooks struct {
	client *voice.Client
	prefs  *voice.PrefsStore
}

// voiceTap follows one model reply in voice mode.
type voiceTap struct {
	hooks    *voiceHooks
	hub      *web.Hub
	id       string
	redactor func() *redact.Redactor
	tracker  voice.Tracker
}

// speechEvent is the JSON body of the "speech" event.
type speechEvent struct {
	Text   string   `json:"text"`
	Chunks []string `json:"chunks"`
}

// filter parses the streamed text so far, sends the speech the first time it
// is complete and returns the text to show, without markers.
func (t *voiceTap) filter(raw string, final bool) string {
	p, speech := t.tracker.Observe(raw, final)
	if speech != "" {
		go t.emit(speech)
	}
	return p.Body
}

// finish cleans the finished turn and falls back to the first sentences of a
// final answer that had no spoken block. Narration before a tool call never
// gets a fallback.
func (t *voiceTap) finish(turn orchestrator.ConversationTurn) orchestrator.ConversationTurn {
	text := turn.Answer
	if turn.Call != nil {
		text = turn.Narration
	}
	body := t.filter(text, true)
	if turn.Call != nil {
		turn.Narration = body
		return turn
	}
	turn.Answer = body
	if !t.tracker.Emitted() {
		if speech := voice.Fallback(body); speech != "" {
			go t.emit(speech)
		}
	}
	return turn
}

// emit redacts the speech, prepares its chunks with the chosen speech plugin
// (or the core default) and publishes the event.
func (t *voiceTap) emit(speech string) {
	r := t.redactor()
	if r == nil {
		return
	}
	clean, err := r.Redact(speech)
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), speechTimeout)
	defer cancel()
	pluginID := ""
	if t.hooks.prefs != nil {
		if p, err := t.hooks.prefs.Get(ctx); err == nil {
			pluginID = p.TTSPlugin
		}
	}
	chunks, _ := t.hooks.client.Prepare(ctx, pluginID, clean)
	if len(chunks) == 0 {
		return
	}
	body, err := json.Marshal(speechEvent{Text: clean, Chunks: chunks})
	if err != nil {
		return
	}
	t.hub.Publish(t.id, web.Event{Name: "speech", Text: string(body)})
}
