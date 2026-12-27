// This file lets saved settings take effect without a restart. A LiveLoop
// holds the current orchestrator loop and is replaced when the limits or the
// model window change. Reload applies tool approvals, skill copies, worker
// context pruning and the loop settings.
package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"falco/internal/appconfig"
	"falco/internal/artifacts"
	"falco/internal/autopilot"
	"falco/internal/channel"
	"falco/internal/ctxprune"
	"falco/internal/inference"
	"falco/internal/instructions"
	"falco/internal/orchestrator"
	"falco/internal/voice"
	"falco/internal/workers"
)

// convKey carries the conversation ID in a context so streamed text reaches
// the right browser.
type convKey struct{}

// workerKey carries the worker ID in a context so a worker's model calls are
// recorded against that worker.
type workerKey struct{}

// LiveLoop is the orchestrator the rest of the application talks to. It
// forwards every call to the current loop, which Reload may replace. A loop that
// is replaced finishes the run it already started; conversation state lives in
// the database, so the new loop continues from it.
type LiveLoop struct {
	mu   sync.RWMutex
	loop *orchestrator.Loop

	// stops holds the cancel function of every run in progress, so the user
	// can stop one.
	stopMu sync.Mutex
	stops  map[string]context.CancelCauseFunc
}

// current returns the loop in use now.
func (l *LiveLoop) current() *orchestrator.Loop {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.loop
}

// set swaps in a new loop.
func (l *LiveLoop) set(loop *orchestrator.Loop) {
	l.mu.Lock()
	l.loop = loop
	l.mu.Unlock()
}

// Run runs one conversation with its ID available to the model wrapper.
func (l *LiveLoop) Run(ctx context.Context, id string) (string, error) {
	runCtx, cancel := context.WithCancelCause(context.WithValue(ctx, convKey{}, id))
	l.stopMu.Lock()
	if l.stops == nil {
		l.stops = map[string]context.CancelCauseFunc{}
	}
	l.stops[id] = cancel
	l.stopMu.Unlock()
	defer func() {
		l.stopMu.Lock()
		delete(l.stops, id)
		l.stopMu.Unlock()
		cancel(nil)
	}()
	answer, err := l.current().Run(runCtx, id)
	if err != nil && errors.Is(context.Cause(runCtx), orchestrator.ErrStopped) {
		// A stop the user asked for is not an error to report.
		return "", nil
	}
	return answer, err
}

// Stop cancels the run in progress for a conversation. It reports whether a
// run was active.
func (l *LiveLoop) Stop(id string) bool {
	l.stopMu.Lock()
	cancel := l.stops[id]
	l.stopMu.Unlock()
	if cancel == nil {
		return false
	}
	cancel(orchestrator.ErrStopped)
	return true
}

// SetTitle renames a conversation.
func (l *LiveLoop) SetTitle(ctx context.Context, id, title string) error {
	return l.current().SetTitle(ctx, id, title)
}

// Delete removes a conversation.
func (l *LiveLoop) Delete(ctx context.Context, id string) error {
	return l.current().Delete(ctx, id)
}

// Orphans lists leftover items: deleted chats that still have data stored and
// finished tasks that belong to no chat.
func (l *LiveLoop) Orphans(ctx context.Context) ([]string, error) {
	return l.current().Orphans(ctx)
}

// PurgeOrphan removes one leftover item: the data a deleted chat left behind,
// or a finished task that belongs to no chat. It does nothing for a live chat.
func (l *LiveLoop) PurgeOrphan(ctx context.Context, id string) error {
	return l.current().PurgeOrphan(ctx, id)
}

// Rewind drops a user message and everything after it.
func (l *LiveLoop) Rewind(ctx context.Context, id string, turn int64) (string, error) {
	return l.current().Rewind(ctx, id, turn)
}

// HasPending reports whether a conversation has unanswered messages.
func (l *LiveLoop) HasPending(ctx context.Context, id string) (bool, error) {
	return l.current().HasPending(ctx, id)
}

// PendingConversations lists conversations that need a run.
func (l *LiveLoop) PendingConversations(ctx context.Context) ([]string, error) {
	return l.current().PendingConversations(ctx)
}

// Status reports a conversation's run state.
func (l *LiveLoop) Status(ctx context.Context, id string) (orchestrator.RunStatus, error) {
	return l.current().Status(ctx, id)
}

// History returns stored conversation messages after a position.
func (l *LiveLoop) History(ctx context.Context, id string, after int64, limit int) ([]orchestrator.ConversationMessage, error) {
	return l.current().History(ctx, id, after, limit)
}

// ResolveUncertain records the user's decision about an interrupted tool call.
func (l *LiveLoop) ResolveUncertain(ctx context.Context, id, note string) error {
	return l.current().ResolveUncertain(ctx, id, note)
}

// Recover marks a run that was interrupted by a restart.
func (l *LiveLoop) Recover(ctx context.Context, id string) error {
	return l.current().Recover(ctx, id)
}

// loopSettings is everything a loop is built from; equal values need no rebuild.
type loopSettings struct {
	maxToolCalls  int
	loopThreshold int
	trigger       int
	target        int
	window        int
}

// buildLoop creates an orchestrator loop for the given settings.
func (a *App) buildLoop(ctx context.Context, ls loopSettings) (*orchestrator.Loop, error) {
	sendSchema, err := json.Marshal(channel.ScheduledSendSchema())
	if err != nil {
		return nil, err
	}
	return orchestrator.NewLoop(ctx, a.DB, a.gateway, a.chat, orchestrator.LoopConfig{
		MaxModelCalls: 4 * ls.maxToolCalls, MaxToolCalls: ls.maxToolCalls,
		MaxSeconds: 600, MaxMessages: 1000, MaxContextBytes: 256 << 10, LoopThreshold: ls.loopThreshold,
		PruneTriggerPercent: ls.trigger, PruneTargetPercent: ls.target, ContextWindowTokens: ls.window,
	},
		orchestrator.WithTimers(a.timers),
		orchestrator.WithScheduleSend(func(ctx context.Context) ([]orchestrator.ScheduleAccount, error) {
			accounts, err := a.channel.ScheduleAccounts(ctx)
			if err != nil {
				return nil, err
			}
			out := make([]orchestrator.ScheduleAccount, 0, len(accounts))
			for _, account := range accounts {
				out = append(out, orchestrator.ScheduleAccount{
					ID: account.ID, Name: account.Name, SendAvailable: account.SendAvailable,
				})
			}
			return out, nil
		}, sendSchema, func(ctx context.Context) (string, error) {
			settings, err := instructions.New(a.DB).GetContext(ctx)
			return settings.Timezone, err
		}),
		orchestrator.WithRecordSearch(a.recordSearch),
		orchestrator.WithLibrary(a.Library),
		orchestrator.WithMailSearch(a.channel),
		orchestrator.WithAttachments(a.attachments),
		orchestrator.WithCards(a.cards),
		orchestrator.WithMemory(a.memory),
		orchestrator.WithTodos(a.todos),
		orchestrator.WithReading(a.reading),
		// The one message to the user per run opens a global chat that records
		// the working chat it came from; save_artifact copies a worker's
		// generated media into the Library.
		orchestrator.WithMessageUser(a.messageUserChat),
		orchestrator.WithArtifacts(artifacts.NewStore(a.db)),
		orchestrator.WithContextSummaries(extractiveSummarizer{}, &a.loopSummaries),
		orchestrator.WithVoiceMode(a.voice.Modes.Active, voice.Instruction),
		orchestrator.WithVoiceTextFunc(a.voiceInstruction),
		orchestrator.WithAutopilot(a.autopilotOn, autopilot.Instruction),
		// Bundled internal-tool skills (see core_skills.go) become loadable
		// with load_skill; each skill ID is bound to its internal tool.
		orchestrator.WithSkills(a.skills, map[string]string{documentCreateSkillID: "document_create"}))
}

// seenSet remembers which names were already reported, so a warning is shown once.
type seenSet struct {
	mu   sync.Mutex
	seen map[string]bool
}

// Add records a name and reports whether it was new.
func (s *seenSet) Add(name string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.seen == nil {
		s.seen = map[string]bool{}
	}
	fresh := !s.seen[name]
	s.seen[name] = true
	return fresh
}

// window resolves one model's context window in tokens: the user's own value,
// then the provider's list, then the public reference list. When none of them
// can say, it uses the small default and warns once per model, because a window
// that is too small makes the agent prune and re-read its own results.
func (a *App) window(ctx context.Context, instanceID, model string, options json.RawMessage) int {
	override, _ := a.Config.GetContextWindow(ctx, instanceID, model)
	w := inference.ResolveWindow(inference.ProviderModels(ctx, a.Config, instanceID), inference.CachedModels(ctx, a.Config), model, override, options)
	if w.Source != inference.WindowUnknown {
		return ctxprune.ResolveWindow(nil, w.Tokens)
	}
	a.warnWindow(model, len(w.Candidates) > 0)
	return ctxprune.DefaultWindowTokens
}

// warnWindow tells the user, once per model, that its context size is unknown.
func (a *App) warnWindow(model string, ambiguous bool) {
	if a.Hub == nil || !a.warnedWindows.Add(model) {
		return
	}
	text := fmt.Sprintf("Falco could not find the context size of %q, so it assumes %d tokens. ", model, ctxprune.DefaultWindowTokens)
	if ambiguous {
		text += "Several similar models are listed with different sizes. Open Settings, Models and pick yours."
	} else {
		text += "Open Settings, Models and enter it."
	}
	a.Hub.SetError("", text)
}

// orchestratorWindow is the window of the orchestrator's model.
func (a *App) orchestratorWindow(ctx context.Context) int {
	role, err := a.Config.GetRole(ctx, appconfig.RoleOrchestrator)
	if err != nil {
		return ctxprune.DefaultWindowTokens
	}
	return a.window(ctx, role.InstanceID, role.Model, role.Options)
}

// workerWindow is the smallest window among all models a multi-turn worker
// may use, so one setting is safe whichever agent-mode model a worker is
// given. One-shot presets (image, audio) are excluded: they make a single
// request with no tools, never accumulate conversation context, and often
// have very small windows (a TTS model may have only 4K tokens) that would
// wrongly constrain every multi-turn worker.
func (a *App) workerWindow(ctx context.Context) int {
	var windows []int
	if role, err := a.Config.GetRole(ctx, appconfig.RoleWorker); err == nil {
		windows = append(windows, a.window(ctx, role.InstanceID, role.Model, role.Options))
	}
	if role, err := a.Config.GetRole(ctx, appconfig.RoleOrchestrator); err == nil {
		windows = append(windows, a.window(ctx, role.InstanceID, role.Model, role.Options))
	}
	if list, err := a.Config.ListWorkerModels(ctx); err == nil {
		for _, wm := range list {
			if wm.Mode == appconfig.ModeOneShot {
				continue
			}
			windows = append(windows, a.window(ctx, wm.InstanceID, wm.Model, wm.Options))
		}
	}
	if len(windows) == 0 {
		return ctxprune.DefaultWindowTokens
	}
	return slices.Min(windows)
}

// workerDefinitionWindow resolves the context window for one worker's own
// model. An empty definition model means the worker role; a named model is
// looked up in the worker model presets. Returns 0 when the model cannot be
// resolved, so the runner falls back to the global pruning window.
func (a *App) workerDefinitionWindow(ctx context.Context, def workers.Definition) int {
	if def.Model == "" {
		role, err := a.Config.GetRole(ctx, appconfig.RoleWorker)
		if err != nil {
			return 0
		}
		return a.window(ctx, role.InstanceID, role.Model, role.Options)
	}
	wm, err := a.Config.ResolveWorkerModel(ctx, def.Model)
	if err != nil {
		return 0
	}
	return a.window(ctx, wm.InstanceID, wm.Model, wm.Options)
}

// chunkTokens limits the chunk size to an eighth of the smallest model window,
// so reading a few chunks never overflows a small window. Stored results keep
// the chunks they were made with.
func chunkTokens(setting, window int) int {
	return max(100, min(setting, window/8))
}

// applyLimits pushes the saved runtime settings and model windows into the
// worker runner (always) and the orchestrator loop (when they changed).
func (a *App) applyLimits(ctx context.Context) error {
	settings, err := a.Config.GetRuntimeSettings(ctx)
	if err != nil {
		return err
	}
	policy, err := ctxprune.PolicyFor(settings, a.workerWindow(ctx))
	if err != nil {
		return err
	}
	if err := a.runner.SetLoopThreshold(settings.LoopThreshold); err != nil {
		return err
	}
	if err := a.Results.SetChunkBytes(chunkTokens(settings.ChunkTokens, min(a.workerWindow(ctx), a.orchestratorWindow(ctx))) * 4); err != nil {
		return err
	}
	if err := a.runner.SetPruning(ctxprune.Config{Policy: policy, Summarizer: a.summarizer, Store: a.summaries, KeepRecent: 8}); err != nil {
		return err
	}
	// Each worker is pruned against its own model's context window, not a
	// global minimum. The resolver returns 0 when the model cannot be
	// resolved, and the runner falls back to the global policy window.
	a.runner.SetWindowResolver(func(ctx context.Context, def workers.Definition) int {
		return a.workerDefinitionWindow(ctx, def)
	})
	ls := loopSettings{
		maxToolCalls: settings.MaxOrchestratorToolCalls, loopThreshold: settings.LoopThreshold,
		trigger: settings.PruneTriggerPercent, target: settings.PruneTargetPercent,
		window: a.orchestratorWindow(ctx),
	}
	if ls == a.applied {
		return nil
	}
	loop, err := a.buildLoop(ctx, ls)
	if err != nil {
		return err
	}
	a.Loop.set(loop)
	a.applied = ls
	return nil
}

// Reload applies saved settings to the running components, so no restart is
// needed. Problems are reported through the hub; they never stop the application.
func (a *App) Reload(ctx context.Context) {
	a.reloadMu.Lock()
	defer a.reloadMu.Unlock()
	if err := a.files.SyncAll(ctx); err != nil && !errors.Is(err, context.Canceled) {
		a.Hub.SetError("", "could not apply file tool settings")
	}
	err := a.tools.sync(ctx)
	if err != nil && !errors.Is(err, context.Canceled) {
		a.Hub.SetError("", "could not apply tool settings")
	}
	if err := a.applyLimits(ctx); err != nil && !errors.Is(err, context.Canceled) {
		a.Hub.SetError("", "could not apply limit settings")
	}
}

// voiceInstruction builds the voice-mode instruction for one turn: the fixed
// text, plus the expression tags of the chosen voice when it has any.
func (a *App) voiceInstruction(ctx context.Context) string {
	prefs, err := a.voice.Prefs.Get(ctx)
	if err != nil {
		return ""
	}
	return voice.InstructionFor(a.voice.Client.RemoteTags(ctx, prefs.TTSPlugin))
}

// autopilotOn reports whether autopilot is on for a conversation. It is read
// for every model call, so switching it applies at once.
func (a *App) autopilotOn(id string) bool {
	if a.autopilot == nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	st, err := a.autopilot.Get(ctx, id)
	return err == nil && st.Enabled
}
