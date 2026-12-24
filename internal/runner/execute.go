// This file runs worker turns and enforces their tool and context limits.
package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"falco/internal/results"
	"falco/internal/skills"
	"falco/internal/toolcallid"
	"falco/internal/workers"
)

// execute runs one worker until it completes, stops, fails or reaches a limit.
func (r *Runner) execute(ctx context.Context, worker workers.Worker) outcome {
	var messages []Message
	var skillState skillContext
	var progress strings.Builder
	historyBytes := len(worker.Definition.Goal) + len(worker.Definition.Instructions)
	var calls, seq int
	var recent []string
	var pending []Turn
	// A worker handed files can read their stored text even without other tools.
	fileIDs, _ := r.workers.AttachmentIDs(ctx, worker.ID)
	canRead := len(worker.Definition.Tools) > 0 || len(fileIDs) > 0
	toolFailures := 0
	wrapUpReads := 0
	// Resolve this worker's own model context window once, so pruning uses
	// the window of the model actually running the worker, not a global
	// minimum across all models.
	windowTokens := r.resolveWindow(ctx, worker.Definition)
	for {
		guidanceIDs, stopped, err := r.loadGuidance(ctx, worker.ID, &messages, &historyBytes)
		if err != nil {
			if errors.Is(err, ErrLimited) {
				return outcome{status: workers.LimitReached, reason: workers.ContextLimit, output: progress.String(), cause: err}
			}
			return outcome{status: workers.Failed, reason: workers.ExecutionError, output: progress.String(), cause: err}
		}
		if stopped {
			return outcome{status: workers.Stopped, output: progress.String(), cause: ErrStopped}
		}
		if len(guidanceIDs) > 0 || len(skillState.pending) > 0 {
			pending = nil
		}
		if err := ctx.Err(); err != nil {
			return outcome{status: workers.Failed, reason: workers.Interrupted, output: progress.String(), cause: err}
		}
		usedCallIDs, err := usedHistoryCallIDs(messages)
		if err != nil {
			return outcome{status: workers.Failed, reason: workers.ExecutionError, output: progress.String(), cause: err}
		}
		def := worker.Definition
		def.Tools = append([]string(nil), def.Tools...)
		var skillIndex []SkillIndexEntry
		if r.skills != nil {
			if allowed(def.Tools, LoadSkillTool) {
				return outcome{status: workers.Failed, reason: workers.ExecutionError, cause: errors.New("worker scope uses reserved core tool")}
			}
			skillIndex, err = r.eligibleSkills(ctx, worker.ID, &skillState, historyBytes)
			if err != nil {
				if errors.Is(err, ErrLimited) {
					return outcome{status: workers.LimitReached, reason: workers.ContextLimit, output: progress.String(), cause: err}
				}
				return outcome{status: workers.Failed, reason: workers.ExecutionError, cause: err}
			}
			if len(skillIndex) > 0 {
				def.Tools = append(def.Tools, LoadSkillTool)
			}
		}
		// A worker that can call tools can also read back its own stored results.
		if canRead {
			if allowed(def.Tools, ReadResultTool) {
				return outcome{status: workers.Failed, reason: workers.ExecutionError, cause: errors.New("worker scope uses reserved core tool")}
			}
			def.Tools = append(def.Tools, ReadResultTool)
		}
		// The five core tool names are reserved no matter whether the
		// application supplies the backing: a worker scope that lists one is
		// refused, so an external tool cannot shadow a core tool. Without the
		// backing the tools are simply not offered.
		fts := r.fileToolsOrNil()
		canFile := len(worker.Definition.Tools) > 0 && fts != nil
		for _, name := range []string{DocumentCreateTool, EditFileLinesTool, ReadFileLinesTool, SearchHelpTool, ReadHelpTool} {
			if allowed(def.Tools, name) {
				return outcome{status: workers.Failed, reason: workers.ExecutionError, cause: errors.New("worker scope uses reserved core tool")}
			}
			if canFile {
				def.Tools = append(def.Tools, name)
			}
		}
		stampRefs(worker.ID, messages, &seq)
		fixedBytes := len(worker.Definition.Goal) + len(worker.Definition.Instructions)
		callsLeft := worker.Definition.MaxToolCalls - calls
		wrapUp := callsLeft <= 0 || timeRunningOut(ctx, worker.Definition.MaxSeconds)
		// When the budget is nearly spent, keep more recent messages in
		// context so the model can synthesize from its findings instead of
		// spending its last calls re-reading pruned results.
		keepRecent := 0 // zero means "use the configured default"
		if callsLeft <= 5 {
			keepRecent = 12
		} else if callsLeft <= 10 {
			keepRecent = 8
		}
		viewMessages, err := r.pruneMessages(ctx, worker.ID, messages, fixedBytes, keepRecent, windowTokens)
		if err == nil {
			// Keep the compacted history, so the next call starts from it and
			// a long run never reaches the history ceiling.
			messages = viewMessages
			historyBytes = fixedBytes
			for _, m := range messages {
				historyBytes += messageSize(m)
			}
		}
		if err != nil {
			if errors.Is(err, ErrLimited) {
				return outcome{status: workers.LimitReached, reason: workers.ContextLimit, output: progress.String(), cause: err}
			}
			// A prune failure that is not a limit usually means the
			// summarizer model call failed. Log it so the cause is
			// diagnosable from the call log.
			if logErr := r.recordCallLog(ctx, worker.ID, workers.LogModelError, "", "context pruning failed: "+err.Error()); errors.Is(logErr, ErrRedaction) {
				return outcome{status: workers.Failed, reason: workers.ExecutionError, cause: ErrRedaction}
			}
			return outcome{status: workers.Failed, reason: workers.ExecutionError, output: progress.String(), cause: err}
		}
		// When wrap-up begins, build a manifest of stored results so the
		// model knows what it can still read with read_result. It is passed
		// as a separate request field, not as a history message, so pruning
		// never removes it.
		manifest := ""
		if wrapUp && canRead {
			manifest = r.resultManifest(ctx, worker.ID)
		}
		request := Request{
			Definition: def, Messages: viewMessages,
			CoreSkillLoading:  r.skills != nil,
			Skills:            append([]skills.Skill(nil), skillState.active...),
			SkillIndex:        append([]SkillIndexEntry(nil), skillIndex...),
			SkillPlaceholders: append([]SkillPlaceholder(nil), skillState.evicted...),
			WorkerID:          worker.ID,
			ToolCallsLeft:     callsLeft,
			WrapUp:            wrapUp,
			WrapUpReadsLeft:   maxWrapUpReads - wrapUpReads,
			ResultManifest:    manifest,
		}
		var turn Turn
		infer := func() error {
			var modelErr error
			turn, modelErr = r.model.Next(ctx, request)
			skillState.pending = nil
			return modelErr
		}
		if len(pending) > 0 && (!request.WrapUp || pending[0].Complete != nil) {
			turn, pending = pending[0], pending[1:]
		} else if len(skillIndex) > 0 {
			pending = nil
			names := make([]string, 0, len(skillIndex))
			for _, entry := range skillIndex {
				names = append(names, entry.Tool)
			}
			err = r.dispatcher.WithAuthorizedNames(ctx, worker.ID, names, infer)
		} else {
			pending = nil
			err = infer()
		}
		if !utf8.ValidString(turn.Partial) {
			return r.failModel(ctx, worker.ID, progress.String(), "model returned invalid partial output", nil)
		}
		if progress.Len()+len(turn.Partial) > maxHistoryBytes {
			if r.redactor != nil {
				return outcome{status: workers.Failed, reason: workers.ExecutionError, cause: ErrRedaction}
			}
			progress.WriteString(prefix(turn.Partial, maxHistoryBytes-progress.Len()))
			return outcome{status: workers.LimitReached, reason: workers.OutputLimit, output: progress.String(), truncated: true, cause: ErrLimited}
		}
		progress.WriteString(turn.Partial)
		// A call cut short by a stop, the time limit or a shutdown is not a model
		// failure; RunNext turns the cancellation into the right outcome.
		if err != nil && ctx.Err() != nil {
			return outcome{status: workers.Failed, reason: workers.Interrupted, output: progress.String(), cause: ctx.Err()}
		}
		if err != nil {
			if errors.Is(err, ErrLimited) {
				// The model hit its output token limit (finish_reason length).
				// This is a limit, not a failure: record it as output_limit.
				if logErr := r.recordCallLog(ctx, worker.ID, workers.LogModelError, "", err.Error()); errors.Is(logErr, ErrRedaction) {
					return outcome{status: workers.Failed, reason: workers.ExecutionError, cause: ErrRedaction}
				}
				return outcome{status: workers.LimitReached, reason: workers.OutputLimit, output: progress.String(), cause: ErrLimited}
			}
			if logErr := r.recordCallLog(ctx, worker.ID, workers.LogModelError, "", err.Error()); errors.Is(logErr, ErrRedaction) {
				return outcome{status: workers.Failed, reason: workers.ExecutionError, cause: ErrRedaction}
			}
			return outcome{status: workers.Failed, reason: workers.ExecutionError, output: progress.String(), cause: fmt.Errorf("model call failed: %w", err)}
		}
		if err := ctx.Err(); err != nil {
			return outcome{status: workers.Failed, reason: workers.Interrupted, output: progress.String(), cause: err}
		}
		if len(turn.Calls) > 0 {
			batch, batchErr := expandCallBatch(turn, def.Tools, usedCallIDs, calls)
			if batchErr != nil {
				return r.failModel(ctx, worker.ID, progress.String(), "model returned an invalid call batch: "+batchErr.Error(), batchErr)
			}
			turn = batch[0]
			pending = append(batch[1:], pending...)
		}
		if turn.Reasoning != "" {
			if !utf8.ValidString(turn.Reasoning) {
				return r.failModel(ctx, worker.ID, progress.String(), "model returned invalid reasoning", nil)
			}
			if logErr := r.recordCallLog(ctx, worker.ID, workers.LogReasoning, "", turn.Reasoning); logErr != nil {
				return outcome{status: workers.Failed, reason: workers.ExecutionError, output: progress.String(), cause: logErr}
			}
		}
		if (turn.Call == nil) == (turn.Complete == nil) {
			return r.failModel(ctx, worker.ID, progress.String(), "model returned an invalid turn", nil)
		}
		// During wrap-up, read_result calls are still executed (up to
		// maxWrapUpReads) so the model can review its stored findings before
		// answering. Any other tool call, or a completion, goes to wrapUp.
		wrapUpRead := request.WrapUp && turn.Call != nil && turn.Call.Name == ReadResultTool && canRead && wrapUpReads < maxWrapUpReads
		if request.WrapUp && !wrapUpRead {
			return r.wrapUp(ctx, worker.ID, turn, guidanceIDs, progress.String(), calls >= worker.Definition.MaxToolCalls)
		}
		if turn.Complete != nil {
			final := turn.Complete
			if !utf8.ValidString(final.Output) || !utf8.ValidString(final.Summary) ||
				strings.TrimSpace(final.Output) == "" || strings.TrimSpace(final.Summary) == "" || len(final.Summary) > maxSummaryBytes {
				return r.failModel(ctx, worker.ID, progress.String(), "model returned an invalid completion", nil)
			}
			if len(final.Output) > maxOutputBytes {
				if r.redactor != nil {
					return outcome{status: workers.Failed, reason: workers.ExecutionError, cause: ErrRedaction}
				}
				return outcome{status: workers.LimitReached, reason: workers.OutputLimit, output: prefix(final.Output, maxOutputBytes), truncated: true, cause: ErrLimited}
			}
			if err := r.acknowledgeGuidance(ctx, worker.ID, guidanceIDs); err != nil {
				return outcome{status: workers.Failed, reason: workers.ExecutionError, output: progress.String(), cause: err}
			}
			return outcome{status: workers.Completed, output: final.Output, summary: final.Summary, media: final.Media}
		}
		call := turn.Call
		if call.ToolCallID != "" && !toolcallid.Valid(call.ToolCallID) {
			return r.failModel(ctx, worker.ID, progress.String(), "model returned an invalid tool-call ID", nil)
		}
		callID := call.ToolCallID
		if callID == "" {
			callID = toolcallid.UniqueWorkerFallback(calls+1, usedCallIDs)
		} else if _, exists := usedCallIDs[callID]; exists {
			return r.failModel(ctx, worker.ID, progress.String(), "model returned a colliding tool-call ID", toolcallid.ErrCollision)
		}
		args, err := canonicalArgs(call.Arguments)
		internalLoad := r.skills != nil && len(*r.assoc()) > 0 && call.Name == LoadSkillTool
		internalRead := call.Name == ReadResultTool && canRead
		internalFile := isFileTool(call.Name) && canFile
		internalHelp := isHelpTool(call.Name) && canFile
		if err != nil || (!internalLoad && !internalRead && !internalFile && !internalHelp && !allowed(worker.Definition.Tools, call.Name)) {
			return r.failModel(ctx, worker.ID, progress.String(), "invalid or unauthorized tool call: "+call.Name, nil)
		}
		key := call.Name + "\x00" + string(args)
		var repeated bool
		recent, repeated = recordCall(recent, key, int(r.loopThreshold.Load()))
		if repeated {
			return outcome{status: workers.LimitReached, reason: workers.LoopGuard, output: progress.String(), cause: ErrLimited}
		}
		// Check again after inference: a stop may have arrived while it ran.
		current, err := r.workers.Get(ctx, worker.ID)
		if err != nil {
			return outcome{status: workers.Failed, reason: workers.ExecutionError, output: progress.String(), cause: r.persistenceError(err)}
		}
		if current.StopRequested {
			return outcome{status: workers.Stopped, output: progress.String(), cause: ErrStopped}
		}
		if err := ctx.Err(); err != nil {
			return outcome{status: workers.Failed, reason: workers.Interrupted, output: progress.String(), cause: err}
		}
		if err := r.acknowledgeGuidance(ctx, worker.ID, guidanceIDs); err != nil {
			return outcome{status: workers.Failed, reason: workers.ExecutionError, output: progress.String(), cause: err}
		}
		if wrapUpRead {
			wrapUpReads++
		} else {
			calls++
		}
		if logErr := r.recordCallLog(ctx, worker.ID, workers.LogToolCall, call.Name, string(args)); logErr != nil {
			return outcome{status: workers.Failed, reason: workers.ExecutionError, output: progress.String(), cause: logErr}
		}
		var text string
		var callErr error
		if internalRead {
			text, callErr = r.readResult(ctx, worker.ID, args)
		} else if internalFile || internalHelp {
			text, callErr = fts.Call(ctx, worker.ID, call.Name, append([]byte(nil), args...))
		} else if r.skills != nil {
			baseBytes := historyBytes + SkillMetadataBytes(skillIndex, nil)
			text, callErr = r.skillCall(ctx, worker.ID, call.Name, args, &skillState, baseBytes)
		} else {
			text, callErr = r.tools.Call(ctx, worker.ID, call.Name, append([]byte(nil), args...))
		}
		if !utf8.ValidString(text) {
			return outcome{status: workers.Failed, reason: workers.ExecutionError, output: progress.String(), cause: errors.New("tool returned invalid output")}
		}
		oversized := len(text) > maxOutputBytes
		if r.redactor != nil {
			text, err = r.redactOutput(text)
			if err != nil {
				return outcome{status: workers.Failed, reason: workers.ExecutionError, cause: err}
			}
		}
		if oversized {
			text = prefix(text, maxOutputBytes)
		}
		// Preserve returned tool output even if the request was cancelled.
		writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), persistTimeout)
		saved, saveErr := r.results.Save(writeCtx, results.Input{
			TaskID: worker.ID, Tool: call.Name, Text: text, Incomplete: callErr != nil || ctx.Err() != nil, Truncated: oversized,
		})
		cancel()
		if saveErr != nil {
			return outcome{status: workers.Failed, reason: workers.ExecutionError, output: progress.String(), cause: r.persistenceError(fmt.Errorf("store tool output: %w", saveErr))}
		}
		if callErr != nil {
			if logErr := r.recordCallLog(ctx, worker.ID, workers.LogToolError, call.Name, callErr.Error()); errors.Is(logErr, ErrRedaction) {
				return outcome{status: workers.Failed, reason: workers.ExecutionError, cause: ErrRedaction}
			}
		} else {
			summaryJSON, _ := json.Marshal(struct {
				ResultID   string `json:"result_id"`
				Bytes      int    `json:"bytes"`
				ChunkCount int    `json:"chunk_count"`
				Incomplete bool   `json:"incomplete"`
				Truncated  bool   `json:"truncated"`
			}{saved.ID, saved.Bytes, saved.ChunkCount, saved.Incomplete, saved.Truncated})
			if logErr := r.recordCallLog(ctx, worker.ID, workers.LogToolResult, call.Name, string(summaryJSON)); logErr != nil {
				return outcome{status: workers.Failed, reason: workers.ExecutionError, output: progress.String(), cause: logErr}
			}
		}
		if oversized {
			return outcome{status: workers.LimitReached, reason: workers.OutputLimit, output: progress.String(), cause: ErrLimited}
		}
		if callErr != nil {
			pending = nil
			if errors.Is(callErr, ErrLimited) {
				return outcome{status: workers.LimitReached, reason: workers.ContextLimit, output: progress.String(), cause: callErr}
			}
			if err := ctx.Err(); err != nil {
				return outcome{status: workers.Failed, reason: workers.Interrupted, output: progress.String(), cause: err}
			}
			// A failing tool (a rate limit, a bad page) is told to the model so
			// it can try something else. Only repeated failures end the worker.
			toolFailures++
			if toolFailures >= maxToolFailures {
				return outcome{status: workers.Failed, reason: workers.ExecutionError, output: progress.String(), cause: fmt.Errorf("tool call failed: %w", callErr)}
			}
			text = toolFailureText(callErr)
			if r.redactor != nil {
				if text, err = r.redactOutput(text); err != nil {
					return outcome{status: workers.Failed, reason: workers.ExecutionError, cause: err}
				}
			}
		} else {
			toolFailures = 0
		}
		message := Message{Kind: "tool", Tool: call.Name, ToolCallID: callID, Arguments: string(args),
			ResultID: saved.ID, Bytes: saved.Bytes, ChunkCount: saved.ChunkCount,
			Incomplete: saved.Incomplete, Truncated: saved.Truncated}
		// The worker sees the text itself. Only an unusually large result is
		// cut, and the note says how to read the rest.
		message.Text = inlineText(text, saved.ID)
		size := len(message.Text) + len(message.Tool) + 2*len(message.ToolCallID) + len(message.Arguments) + len(message.ResultID)
		if historyBytes+size > r.historyCeiling() || len(messages) >= maxMessages {
			return outcome{status: workers.LimitReached, reason: workers.ContextLimit, output: progress.String(), cause: ErrLimited}
		}
		historyBytes += size
		messages = append(messages, message)
		if r.skills != nil {
			baseBytes := historyBytes + SkillMetadataBytes(skillIndex, nil)
			if err := r.pruneSkills(&skillState, baseBytes, ""); err != nil {
				return outcome{status: workers.LimitReached, reason: workers.ContextLimit, output: progress.String(), cause: err}
			}
		}
	}
}

// expandCallBatch validates all calls before execution and makes single-call
// turns so the normal stop, permission, budget and result checks stay in use.
func expandCallBatch(turn Turn, tools []string, used map[string]struct{}, calls int) ([]Turn, error) {
	count := len(turn.Calls)
	if turn.Complete != nil {
		count++
	}
	if turn.Call != nil || len(turn.Calls) == 0 || count > 16 {
		return nil, errors.New("model returned an invalid call batch")
	}
	reserved := make(map[string]struct{}, len(used)+len(turn.Calls))
	for id := range used {
		reserved[id] = struct{}{}
	}
	for _, call := range turn.Calls {
		if call.ToolCallID == "" {
			continue
		}
		if !toolcallid.Valid(call.ToolCallID) {
			return nil, errors.New("model returned an invalid tool-call ID")
		}
		if _, exists := reserved[call.ToolCallID]; exists {
			return nil, toolcallid.ErrCollision
		}
		reserved[call.ToolCallID] = struct{}{}
	}
	batch := make([]Turn, 0, len(turn.Calls)+1)
	for i, call := range turn.Calls {
		if !allowed(tools, call.Name) {
			return nil, errors.New("invalid or unauthorized tool call")
		}
		args, err := canonicalArgs(call.Arguments)
		if err != nil {
			return nil, err
		}
		call.Arguments = args
		if call.ToolCallID == "" {
			call.ToolCallID = toolcallid.UniqueWorkerFallback(calls+i+1, reserved)
			reserved[call.ToolCallID] = struct{}{}
		}
		batch = append(batch, Turn{Call: &call})
	}
	if turn.Complete != nil {
		final := turn.Complete
		if !utf8.ValidString(final.Output) || !utf8.ValidString(final.Summary) ||
			strings.TrimSpace(final.Output) == "" || strings.TrimSpace(final.Summary) == "" ||
			len(final.Output) > maxOutputBytes || len(final.Summary) > maxSummaryBytes {
			return nil, errors.New("model returned an invalid completion")
		}
		batch = append(batch, Turn{Complete: final})
	}
	batch[0].Reasoning = turn.Reasoning
	return batch, nil
}

// maxToolFailures is how many tool calls in a row may fail before the worker
// gives up. Each earlier failure is reported to the model to work around.
const maxToolFailures = 3

// maxWrapUpReads caps how many read_result calls the model may make during
// wrap-up, so a model that keeps reading instead of answering cannot loop
// forever past its tool-call budget.
const maxWrapUpReads = 10

// toolFailureText is the message the model sees when a tool call fails.
func toolFailureText(err error) string {
	msg := err.Error()
	if len(msg) > 500 {
		msg = prefix(msg, 500)
	}
	return "The tool call failed: " + msg + "\nTry a different tool or approach, or finish with what you already have."
}

// wrapUp handles the last model turn after the tool budget is spent. The model
// was asked for a final answer from what it already gathered. If it gives a
// valid one, the worker completes with it so work is not lost; otherwise the worker ends at its tool limit as before.
func (r *Runner) wrapUp(ctx context.Context, id string, turn Turn, guidanceIDs []int64, progress string, toolsSpent bool) outcome {
	reason := workers.TimeLimit
	if toolsSpent {
		reason = workers.ToolLimit
	}
	limited := outcome{status: workers.LimitReached, reason: reason, output: progress, cause: ErrLimited}
	final := turn.Complete
	if final == nil || !utf8.ValidString(final.Output) || !utf8.ValidString(final.Summary) ||
		strings.TrimSpace(final.Output) == "" || strings.TrimSpace(final.Summary) == "" ||
		len(final.Output) > maxOutputBytes {
		return limited
	}
	if err := r.acknowledgeGuidance(ctx, id, guidanceIDs); err != nil {
		return limited
	}
	return outcome{status: workers.Completed, output: final.Output, summary: final.Summary, media: final.Media}
}

// timeRunningOut reports whether so little of the time budget is left that the
// worker should stop using tools and write up what it has. The reserve is 45
// seconds, or a third of a very short budget, so the last model call can finish.
func timeRunningOut(ctx context.Context, maxSeconds int) bool {
	deadline, ok := ctx.Deadline()
	if !ok {
		return false
	}
	reserve := 45 * time.Second
	if short := time.Duration(maxSeconds) * time.Second / 3; short < reserve {
		reserve = short
	}
	return time.Until(deadline) < reserve
}

// usedHistoryCallIDs validates prior pairs and reserves IDs before another dispatch.
func usedHistoryCallIDs(messages []Message) (map[string]struct{}, error) {
	used := make(map[string]struct{})
	for _, message := range messages {
		if message.Kind != "tool" || message.ToolCallID == "" {
			continue
		}
		if !toolcallid.Valid(message.ToolCallID) {
			return nil, errors.New("worker history contains an invalid tool-call ID")
		}
		if _, exists := used[message.ToolCallID]; exists {
			return nil, toolcallid.ErrCollision
		}
		used[message.ToolCallID] = struct{}{}
	}
	callNumber := 0
	for _, message := range messages {
		if message.Kind != "tool" {
			continue
		}
		callNumber++
		callID := message.ToolCallID
		if callID == "" {
			callID = toolcallid.UniqueWorkerFallback(callNumber, used)
			used[callID] = struct{}{}
		}
	}
	return used, nil
}

// acknowledgeGuidance records ordered delivery after a valid model response.
func (r *Runner) acknowledgeGuidance(ctx context.Context, workerID string, ids []int64) error {
	for _, id := range ids {
		if err := r.workers.AcknowledgeGuidance(ctx, workerID, id); err != nil {
			return r.persistenceError(fmt.Errorf("acknowledge guidance: %w", err))
		}
	}
	return nil
}

// prefix keeps at most size bytes without splitting a UTF-8 character.
func prefix(text string, size int) string {
	if len(text) <= size {
		return text
	}
	for size > 0 && !utf8.RuneStart(text[size]) {
		size--
	}
	return text[:size]
}

// loadGuidance collects queued messages without acknowledging them before inference.
func (r *Runner) loadGuidance(ctx context.Context, id string, messages *[]Message, size *int) ([]int64, bool, error) {
	current, err := r.workers.Get(ctx, id)
	if err != nil {
		return nil, false, r.persistenceError(fmt.Errorf("read worker state: %w", err))
	}
	if current.StopRequested {
		return nil, true, nil
	}
	var ids []int64
	var after int64
	for {
		guidance, err := r.workers.PendingGuidanceAfter(ctx, id, after, 100)
		if err != nil {
			return nil, false, r.persistenceError(fmt.Errorf("read guidance: %w", err))
		}
		if len(guidance) == 0 {
			return ids, false, nil
		}
		for _, item := range guidance {
			if *size+len(item.Content) > r.historyCeiling() || len(*messages) >= maxMessages {
				return nil, false, ErrLimited
			}
			*messages = append(*messages, Message{Kind: "guidance", Text: item.Content})
			*size += len(item.Content)
			ids = append(ids, item.ID)
			after = item.ID
		}
	}
}

// allowed checks the worker's immutable list before any tool is called.
func allowed(tools []string, name string) bool {
	for _, tool := range tools {
		if tool == name {
			return true
		}
	}
	return false
}

// canonicalArgs normalizes a bounded JSON object before comparison and dispatch.
func canonicalArgs(raw []byte) ([]byte, error) {
	if len(raw) == 0 || len(raw) > maxArgsBytes || !utf8.Valid(raw) || !json.Valid(raw) {
		return nil, errors.New("invalid tool arguments")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var object map[string]any
	if err := decoder.Decode(&object); err != nil || object == nil {
		return nil, errors.New("tool arguments must be an object")
	}
	canonical, err := json.Marshal(object)
	if err != nil || len(canonical) > maxArgsBytes {
		return nil, errors.New("invalid canonical tool arguments")
	}
	return canonical, nil
}

// recordCallLog redacts, bounds and persists one worker call-log entry fail-closed.
func (r *Runner) recordCallLog(ctx context.Context, workerID string, kind workers.LogKind, name, detail string) error {
	if !utf8.ValidString(detail) {
		if r.redactor != nil {
			return ErrRedaction
		}
		detail = strings.ToValidUTF8(detail, "")
	}
	if r.redactor != nil {
		var err error
		detail, err = r.redactOutput(detail)
		if err != nil {
			return err
		}
	}
	detail = prefix(detail, workers.MaxCallLogDetailBytes)
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), persistTimeout)
	defer cancel()
	return r.persistenceError(r.workers.AppendCallLog(writeCtx, workerID, kind, name, detail))
}

// maxInlineBytes is the most tool-result text shown to a worker model at once.
// The full result is always stored for the orchestrator.
var maxInlineBytes = 40 << 10

// inlineText returns the text a worker model sees for one tool result. A result
// over maxInlineBytes is cut at a character boundary with a plain note.
func inlineText(text, resultID string) string {
	if len(text) <= maxInlineBytes {
		return text
	}
	cut := maxInlineBytes
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return text[:cut] + fmt.Sprintf("\n[Only the first %d of %d bytes are shown here. Read all of it in parts with read_result and result_id %q.]", cut, len(text), resultID)
}

// recordCall adds a call to the recent ones and reports whether the same call
// now appears threshold times among the last 2*threshold calls. This also
// catches loops that alternate between a few calls, not only back-to-back ones.
func recordCall(recent []string, key string, threshold int) ([]string, bool) {
	recent = append(recent, key)
	if n := 2 * threshold; len(recent) > n {
		recent = recent[len(recent)-n:]
	}
	count := 0
	for _, k := range recent {
		if k == key {
			count++
		}
	}
	return recent, count >= threshold
}

// failModel logs a model-side failure in the call log and returns the failed
// outcome. Every invalid-turn path goes through here so the cause is
// diagnosable from the worker's call log, not just the generic execution_error.
// When the log write itself cannot be safely redacted, the cause becomes
// ErrRedaction so no unredacted text reaches storage. A non-nil cause is
// wrapped so sentinel errors (like toolcallid.ErrCollision) survive errors.Is.
func (r *Runner) failModel(ctx context.Context, workerID, output, detail string, cause error) outcome {
	if logErr := r.recordCallLog(ctx, workerID, workers.LogModelError, "", detail); errors.Is(logErr, ErrRedaction) {
		return outcome{status: workers.Failed, reason: workers.ExecutionError, cause: ErrRedaction}
	}
	if cause == nil {
		cause = errors.New(detail)
	}
	return outcome{status: workers.Failed, reason: workers.ExecutionError, output: output, cause: cause}
}
