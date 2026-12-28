// Package runner executes claimed workers using injected model and tool interfaces.
package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"falco/internal/artifacts"
	"falco/internal/attachments"
	"falco/internal/ctxprune"
	"falco/internal/redact"
	"falco/internal/results"
	"falco/internal/skills"
	"falco/internal/tooldispatch"
	"falco/internal/workers"
)

const (
	maxConcurrency  = 64
	maxHistoryBytes = 512 << 10
	// maxWindowHistoryBytes bounds the in-memory history of a worker whose
	// model has a large window; compaction keeps it far below this in practice.
	maxWindowHistoryBytes = 8 << 20
	maxMessages           = 4096
	maxOutputBytes        = 16 << 20
	maxSummaryBytes       = 32768
	maxArgsBytes          = 32768
	persistTimeout        = 10 * time.Second
)

// ErrLimited reports that an execution reached a configured or safety limit.
var ErrLimited = errors.New("worker reached a limit")

// ErrStopped reports that a worker stopped after an explicit request.
var ErrStopped = errors.New("worker was stopped")

// Model produces ordered tool requests or a final answer per call.
type Model interface {
	Next(context.Context, Request) (Turn, error)
}

// Tools calls an injected tool implementation after the worker scope check.
type Tools interface {
	Call(ctx context.Context, workerID, name string, args []byte) (string, error)
}

// Request gives the model the worker's definition and accumulated messages.
type Request struct {
	Definition workers.Definition
	Messages   []Message
	// CoreSkillLoading records trusted constructor opt-in, not current tool availability.
	CoreSkillLoading bool
	// Skills contains only explicitly activated, currently eligible bundled text.
	Skills []skills.Skill
	// SkillIndex exposes only currently authorized bundled IDs and their tool aliases.
	SkillIndex []SkillIndexEntry
	// SkillPlaceholders explains how to reload currently eligible evicted skill text.
	SkillPlaceholders []SkillPlaceholder
	// ToolCallsLeft is how many tool calls the worker may still make.
	ToolCallsLeft int
	// WrapUp asks for a final answer now: only read_result and finish are offered.
	WrapUp bool
	// WrapUpReadsLeft is how many read_result calls remain during wrap-up.
	// Zero means read_result is not offered during wrap-up.
	WrapUpReadsLeft int
	// ResultManifest lists the worker's stored results as "id (bytes)" lines,
	// injected into the context when wrap-up begins so the model knows what
	// it can still read. Empty when there are no stored results.
	ResultManifest string
	// Context is the current date, time and place note, built per request.
	Context string
	// WorkerID identifies the worker making the call, for usage accounting.
	WorkerID string
	// ToolSchemas holds the argument schema of each worker tool, by tool name,
	// so the model sees real argument types instead of a bare object.
	ToolSchemas map[string]json.RawMessage
	// Images are pictures the main agent handed to this worker. They are
	// added by the model layer and sent with the goal; they are user data.
	Images []attachments.Picture
}

// Message carries guidance or a tool call and its stored result.
type Message struct {
	Kind       string
	Text       string
	Tool       string
	ToolCallID string
	Arguments  string
	ResultID   string
	Bytes      int
	ChunkCount int
	Incomplete bool
	Truncated  bool
	// Ref names the message for summary sources. It stays the same when
	// earlier messages are compacted away, so a summary can always be traced.
	Ref string
	// Summary marks a stored summary that replaced older messages.
	Summary bool
}

// ToolCall is one named operation with a JSON object as arguments.
type ToolCall struct {
	ToolCallID string
	Name       string
	Arguments  []byte
}

// Completion is the worker's final output and concise explanation.
type Completion struct {
	Output  string
	Summary string
	// Media holds generated images and audio. The results store checks and
	// saves them with the output; the model never sees their bytes again.
	Media []artifacts.Item
}

// Turn contains calls to execute in order or a completion, with optional text.
type Turn struct {
	Call *ToolCall
	// Calls cannot be combined with Call. Complete may follow the batch.
	Calls     []ToolCall
	Complete  *Completion
	Partial   string
	Reasoning string
}

// WindowResolver returns the context window in tokens for a worker's model.
// It is called once per execute loop, not per turn. A zero return means
// "use the global pruning config window".
type WindowResolver func(ctx context.Context, definition workers.Definition) int

// Runner limits concurrent runs in this process and tracks cancellable calls.
type Runner struct {
	workers        *workers.Store
	results        *results.Store
	model          Model
	tools          Tools
	loopThreshold  atomic.Int64
	slots          chan struct{}
	mu             sync.Mutex
	active         map[string]context.CancelFunc
	skills         *skills.Store
	dispatcher     *tooldispatch.Dispatcher
	associations   atomic.Pointer[map[string]tooldispatch.Binding] // replaced whole, never edited
	redactor       *redact.Redactor
	source         func() *redact.Redactor
	prune          *ctxprune.Config
	windowResolver WindowResolver
	library        LibraryReader
	fileTools      FileTools
}

// New constructs a runner after checking that both stores share a file.
func New(ctx context.Context, workerStore *workers.Store, resultStore *results.Store, model Model, tools Tools, concurrency, loopThreshold int, options ...Option) (*Runner, error) {
	if workerStore == nil || resultStore == nil || model == nil || tools == nil ||
		concurrency < 1 || concurrency > maxConcurrency || loopThreshold < 2 || loopThreshold > 100 {
		return nil, errors.New("invalid runner configuration")
	}
	if len(options) > 1 || (len(options) == 1 && options[0].redactor == nil) {
		return nil, errors.New("invalid runner redactor configuration")
	}
	// Apply trusted reporting protection before any database identity check.
	r := &Runner{
		workers: workerStore, results: resultStore, model: model, tools: tools,
		slots:  make(chan struct{}, concurrency),
		active: make(map[string]context.CancelFunc),
	}
	r.loopThreshold.Store(int64(loopThreshold))
	if len(options) == 1 {
		r.redactor = options[0].redactor
		r.source = options[0].source
	}
	workerPath, err := workerStore.DatabasePath(ctx)
	if err != nil {
		return nil, r.persistenceError(fmt.Errorf("check worker database: %w", err))
	}
	resultPath, err := resultStore.DatabasePath(ctx)
	if err != nil {
		return nil, r.persistenceError(fmt.Errorf("check result database: %w", err))
	}
	if workerPath == "" || workerPath != resultPath {
		return nil, errors.New("worker and result stores must share a file-backed database")
	}
	return r, nil
}

// RunNext claims and runs one worker, returning its ID even if execution fails.
func (r *Runner) RunNext(ctx context.Context) (id string, err error) {
	// Apply reporting protection to every exit, including failures before execution.
	defer func() { err = r.protectedCause(err) }()
	select {
	case r.slots <- struct{}{}:
		defer func() { <-r.slots }()
	case <-ctx.Done():
		return "", ctx.Err()
	}
	worker, err := r.workers.ClaimNext(ctx)
	if err != nil {
		return "", r.persistenceError(err)
	}
	runCtx, cancel := context.WithTimeout(ctx, time.Duration(worker.Definition.MaxSeconds)*time.Second)
	r.mu.Lock()
	r.active[worker.ID] = cancel
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		delete(r.active, worker.ID)
		r.mu.Unlock()
		cancel()
	}()

	result := r.execute(runCtx, worker)
	// Cancellation must not prevent recording the outcome.
	writeCtx, writeCancel := context.WithTimeout(context.WithoutCancel(ctx), persistTimeout)
	defer writeCancel()
	if runCtx.Err() != nil && !errors.Is(result.cause, ErrRedaction) {
		current, err := r.workers.Get(writeCtx, worker.ID)
		if err != nil {
			inspectionErr := r.persistenceError(fmt.Errorf("inspect cancelled worker: %w", err))
			if r.redactor != nil {
				inspectionErr = errors.Join(inspectionErr, runCtx.Err())
			}
			return worker.ID, inspectionErr
		}
		switch {
		case current.StopRequested:
			result = outcome{status: workers.Stopped, output: result.output, truncated: result.truncated, cause: ErrStopped}
		case errors.Is(runCtx.Err(), context.DeadlineExceeded) && ctx.Err() == nil:
			result = outcome{status: workers.LimitReached, reason: workers.TimeLimit, output: result.output, truncated: result.truncated, cause: ErrLimited}
		default:
			result = outcome{status: workers.Failed, reason: workers.Interrupted, output: result.output, truncated: result.truncated, cause: runCtx.Err()}
		}
	}
	if err := r.finish(writeCtx, worker.ID, result); err != nil {
		if r.redactor != nil {
			return worker.ID, errors.Join(err, result.cause)
		}
		return worker.ID, err
	}
	return worker.ID, result.cause
}

// Stop records a stop request and cancels an active cooperative call.
func (r *Runner) Stop(ctx context.Context, id string) error {
	if err := r.workers.RequestStop(ctx, id); err != nil {
		return r.persistenceError(err)
	}
	r.mu.Lock()
	cancel := r.active[id]
	r.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	return nil
}

// DatabasePath identifies the database shared by the runner's stores.
func (r *Runner) DatabasePath(ctx context.Context) (string, error) {
	path, err := r.workers.DatabasePath(ctx)
	return path, r.persistenceError(err)
}

// outcome separates a worker's result from the caller-visible execution error.
type outcome struct {
	status    workers.Status
	reason    workers.Reason
	summary   string
	output    string
	truncated bool
	cause     error
	media     []artifacts.Item
}

// finish persists a final or partial result before recording its terminal state.
func (r *Runner) finish(ctx context.Context, id string, result outcome) error {
	if r.redactor != nil && errors.Is(result.cause, ErrRedaction) {
		return r.redactionFailure(ctx, id)
	}
	if result.summary == "" {
		switch result.status {
		case workers.Stopped:
			result.summary = "Stopped before completion."
		case workers.LimitReached:
			result.summary = "Stopped after reaching a limit."
		case workers.Failed:
			result.summary = "Execution did not complete."
			if result.reason == workers.Interrupted {
				result.summary = workers.InterruptedSummary
			}
		}
	}
	var err error
	result.output, err = r.redactOutput(result.output)
	if err != nil {
		return r.redactionFailure(ctx, id)
	}
	// Check the summary before any result write, including failure summaries.
	result.summary, err = r.redactOutput(result.summary)
	if err != nil || len(result.summary) > maxSummaryBytes {
		return r.redactionFailure(ctx, id)
	}
	saved, err := r.results.Save(ctx, results.Input{
		TaskID: id, Text: result.output, Incomplete: result.status != workers.Completed, Truncated: result.truncated,
		Media: result.media,
	})
	if err != nil && len(result.media) > 0 && isMediaRejection(err) {
		// Bad media must not lose the worker's text: keep the text and say why the media is missing.
		result.output += "\n\nGenerated media was discarded: " + mediaReason(err) + "."
		saved, err = r.results.Save(ctx, results.Input{
			TaskID: id, Text: result.output, Incomplete: result.status != workers.Completed, Truncated: result.truncated,
		})
	}
	if err != nil {
		finishErr := r.workers.Finish(ctx, id, workers.Failed, workers.ExecutionError, "", "")
		return r.persistenceError(errors.Join(fmt.Errorf("store worker output: %w", err), finishErr))
	}
	if result.status == workers.Completed && saved.Incomplete {
		result.status = workers.LimitReached
		result.reason = workers.OutputLimit
		result.summary = "Output exceeded the storage limit."
		result.cause = ErrLimited
		result.summary, err = r.redactOutput(result.summary)
		if err != nil {
			return r.redactionFailure(ctx, id)
		}
	}
	err = r.workers.Finish(ctx, id, result.status, result.reason, result.summary, saved.ID)
	if errors.Is(err, workers.ErrConflict) {
		current, getErr := r.workers.Get(ctx, id)
		if getErr != nil {
			return r.persistenceError(fmt.Errorf("inspect worker finish conflict: %w", getErr))
		}
		if current.StopRequested && current.Status == workers.Running {
			// A stop request that arrived while the worker ran wins over a
			// completed or limit-reached outcome; the output stays as
			// incomplete progress.
			resultID := saved.ID
			if result.status == workers.Completed {
				partial, saveErr := r.results.Save(ctx, results.Input{TaskID: id, Text: result.output, Incomplete: true})
				if saveErr != nil {
					finishErr := r.workers.Finish(ctx, id, workers.Failed, workers.ExecutionError, "", "")
					return r.persistenceError(errors.Join(fmt.Errorf("store stopped worker output: %w", saveErr), finishErr))
				}
				resultID = partial.ID
			}
			if stopErr := r.workers.Finish(ctx, id, workers.Stopped, "", "", resultID); stopErr != nil {
				return r.persistenceError(fmt.Errorf("finish stopped worker: %w", stopErr))
			}
			return ErrStopped
		}
	}
	if err != nil {
		finishErr := r.workers.Finish(ctx, id, workers.Failed, workers.ExecutionError, "", "")
		return r.persistenceError(errors.Join(fmt.Errorf("finish worker: %w", err), finishErr))
	}
	if result.cause != nil && errors.Is(result.cause, ErrLimited) {
		return ErrLimited
	}
	return nil
}

// SetLoopThreshold changes how many identical calls in a row stop a worker.
// Workers already running pick it up on their next call.
func (r *Runner) SetLoopThreshold(n int) error {
	if n < 2 || n > 100 {
		return errors.New("invalid loop threshold")
	}
	r.loopThreshold.Store(int64(n))
	return nil
}

// isMediaRejection reports whether a save failed because the media broke a rule.
func isMediaRejection(err error) bool {
	return errors.Is(err, artifacts.ErrNotAllowed) || errors.Is(err, artifacts.ErrTooLarge) || errors.Is(err, artifacts.ErrTooMany)
}

// mediaReason names the rule a rejected media set broke, in plain words.
func mediaReason(err error) string {
	switch {
	case errors.Is(err, artifacts.ErrTooMany):
		return "too many items"
	case errors.Is(err, artifacts.ErrTooLarge):
		return "an item was empty or too large"
	default:
		return "an item was not an allowed image or audio type"
	}
}
