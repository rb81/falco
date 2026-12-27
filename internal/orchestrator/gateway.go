// Package orchestrator exposes internal worker and result operations.
package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"falco/internal/appconfig"
	"falco/internal/attachments"
	"falco/internal/content"
	"falco/internal/embed"
	"falco/internal/redact"
	"falco/internal/results"
	"falco/internal/runner"
	"falco/internal/workers"
)

const (
	maxReadChunks   = 16
	maxReadBytes    = 64 << 10
	maxSearchHits   = 20
	maxSnippetBytes = 1024
	maxWorkerList   = 50
	maxGoalBytes    = 256
	maxWorkerModels = 20
	// maxInspectEvents bounds the lifecycle events embedded in an inspection.
	maxInspectEvents = 20
	// maxLogEntries bounds one page of call logs.
	maxLogEntries = 50
	// maxLogDetailBytes bounds each call-log detail returned to the orchestrator.
	maxLogDetailBytes = 1024
)

// errRejected marks a spawn refused before anything was written, so the caller
// can treat it as a plain validation failure rather than an uncertain outcome.
var errRejected = errors.New("worker request rejected")

// ErrNoticeUsage marks a notice_decide call that asked for something the
// notice's owner does not allow (for example deciding a timer notice, which
// uses timer_run and timer_discard). Handlers return it wrapped before
// mutating anything; the loop feeds it back to the model as plain feedback
// instead of treating the run as an uncertain mutation.
var ErrNoticeUsage = errors.New("notice usage")

// Limits bounds the per-worker limits an orchestrator may select.
// Default values apply when the orchestrator omits a limit; zero means "use the maximum".
type Limits struct {
	MaxToolCalls     int
	MaxSeconds       int
	DefaultToolCalls int
	DefaultSeconds   int
}

// Gateway connects internal operations to a shared database and runner.
type Gateway struct {
	workers      *workers.Store
	results      *results.Store
	runner       *runner.Runner
	limits       Limits
	limitsSource func(context.Context) (Limits, error)
	models       WorkerModelCatalog
	notify       func()
	redactor     func() *redact.Redactor
	usage        WorkerUsageSource
	files        *attachments.Store
	library      func(ctx context.Context, fileID string) error
	search       Searcher
}

// WorkerUsageSource reports a worker's model-call and token totals.
type WorkerUsageSource func(ctx context.Context, workerID string) (calls, input, output int64, err error)

// WorkerStats is a small live summary of a worker: how much of its budget it
// has used and what it did last. It lets the agent supervise without reading
// every log entry. Model-call and token counts stay zero when no usage source
// is configured.
type WorkerStats struct {
	ToolCalls      int
	MaxToolCalls   int
	ModelCalls     int64
	InputTokens    int64
	OutputTokens   int64
	ElapsedSeconds int
	MaxSeconds     int
	LastToolCall   string
}

// ResultView describes a result and includes small complete text inline.
type ResultView struct {
	Info          results.Result
	Inline        *string
	RetrievalHint string
}

// WorkerView combines worker state, its first lifecycle events and its result when available.
type WorkerView struct {
	Worker     workers.Worker
	Stats      WorkerStats
	Events     []workers.Event
	EventsMore bool
	Result     *ResultView
}

// LogEntry is one redacted, bounded call-log entry.
type LogEntry struct {
	ID              int64
	CreatedAt       time.Time
	Kind            workers.LogKind
	Name            string
	Detail          string
	DetailTruncated bool
}

// LogPage is a page of call logs; use NextAfterID to continue when More is true.
type LogPage struct {
	WorkerID    string
	Status      workers.Status
	Entries     []LogEntry
	NextAfterID int64
	More        bool
}

// WorkerModelInfo describes a selectable worker model for the orchestrator.
type WorkerModelInfo struct {
	Name string
	// Capabilities are the output types the worker makes; Inputs are the
	// input types it accepts (text always, image and audio when listed).
	Capabilities []string
	Inputs       []string
	// OneShot workers make a single request with no tools. Notes is the
	// owner's advice to the agent on how to use the worker. When the agent
	// names no preset, the worker role from the Models settings is used.
	OneShot bool
	Notes   string
}

// WorkerSummary keeps list responses small while identifying each worker.
type WorkerSummary struct {
	ID            string
	Goal          string
	GoalTruncated bool
	Status        workers.Status
	StopRequested bool
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

// SearchHit identifies a matching chunk and its bounded excerpt.
type SearchHit struct {
	ResultID         string
	ChunkNumber      int
	Excerpt          string
	ExcerptTruncated bool
}

// SearchPage reports matches and whether another page is available.
type SearchPage struct {
	Hits       []SearchHit
	NextOffset int
	More       bool
	// Mode is how the hits were found: "keyword", "meaning" or "hybrid".
	Mode string `json:",omitempty"`
	// Note explains why meaning search was not used, when it matters.
	Note string `json:",omitempty"`
}

// ChunkPage contains bounded result text and a continuation when needed.
type ChunkPage struct {
	Info      results.Result
	Chunks    []results.Chunk
	NextChunk int
}

// New connects stores and runner only when they use the same file-backed database.
func New(ctx context.Context, ws *workers.Store, rs *results.Store, run *runner.Runner, limits Limits, options ...GatewayOption) (*Gateway, error) {
	if ws == nil || rs == nil || run == nil || !validLimits(limits) {
		return nil, errors.New("invalid orchestrator configuration")
	}
	workerPath, err := ws.DatabasePath(ctx)
	if err != nil {
		return nil, fmt.Errorf("check worker database: %w", err)
	}
	resultPath, err := rs.DatabasePath(ctx)
	if err != nil {
		return nil, fmt.Errorf("check result database: %w", err)
	}
	runnerPath, err := run.DatabasePath(ctx)
	if err != nil {
		return nil, fmt.Errorf("check runner database: %w", err)
	}
	if workerPath == "" || workerPath != resultPath || workerPath != runnerPath {
		return nil, errors.New("orchestrator components must share a file-backed database")
	}
	g := &Gateway{workers: ws, results: rs, runner: run, limits: limits}
	for _, option := range options {
		option(g)
	}
	return g, nil
}

// validLimits checks maximums against hard ceilings and defaults against maximums.
func validLimits(l Limits) bool {
	return l.MaxToolCalls >= 1 && l.MaxToolCalls <= workers.MaxToolCalls &&
		l.MaxSeconds >= 1 && l.MaxSeconds <= workers.MaxRunSeconds &&
		l.DefaultToolCalls >= 0 && l.DefaultToolCalls <= l.MaxToolCalls &&
		l.DefaultSeconds >= 0 && l.DefaultSeconds <= l.MaxSeconds
}

// currentLimits re-reads configured limits so settings changes apply to new workers.
func (g *Gateway) currentLimits(ctx context.Context) (Limits, error) {
	if g.limitsSource == nil {
		return g.limits, nil
	}
	limits, err := g.limitsSource(ctx)
	if err != nil {
		return Limits{}, fmt.Errorf("read worker limits: %w", err)
	}
	if !validLimits(limits) {
		return Limits{}, errors.New("configured worker limits are invalid")
	}
	return limits, nil
}

// Spawn queues a worker only when its requested limits fit the configured policy.
func (g *Gateway) Spawn(ctx context.Context, definition workers.Definition) (workers.Worker, error) {
	return g.spawn(ctx, definition, "")
}

// spawn applies defaults and policy, resolves the worker model and binds
// loop-created workers to their originating conversation.
func (g *Gateway) spawn(ctx context.Context, definition workers.Definition, conversationID string) (workers.Worker, error) {
	limits, err := g.currentLimits(ctx)
	if err != nil {
		return workers.Worker{}, err
	}
	if definition.MaxToolCalls == 0 {
		definition.MaxToolCalls = firstPositive(limits.DefaultToolCalls, limits.MaxToolCalls)
	}
	// A smaller request than the configured default only starves research
	// workers, so the default is a floor.
	if floor := firstPositive(limits.DefaultToolCalls, 0); definition.MaxToolCalls < floor {
		definition.MaxToolCalls = floor
	}
	if definition.MaxSeconds == 0 {
		definition.MaxSeconds = firstPositive(limits.DefaultSeconds, limits.MaxSeconds)
	}
	if definition.MaxToolCalls < 1 || definition.MaxToolCalls > limits.MaxToolCalls ||
		definition.MaxSeconds < 1 || definition.MaxSeconds > limits.MaxSeconds {
		return workers.Worker{}, fmt.Errorf("%w: worker limits exceed configured policy", errRejected)
	}
	// The model catalog is optional, but file ownership is not: a worker must
	// never be bound to another conversation's attachments, so checkFiles runs
	// on every path. Without a catalog there is no resolved model, and only the
	// model-capability sub-checks are skipped.
	var model *appconfig.WorkerModel
	if g.models != nil {
		resolved, err := g.resolveModel(ctx, definition.Model)
		if err != nil {
			return workers.Worker{}, err
		}
		if resolved.Name != "" {
			if resolved.Mode == appconfig.ModeOneShot && len(definition.Tools) > 0 {
				return workers.Worker{}, fmt.Errorf("%w: worker model %q is one-shot and cannot use tools; leave tools empty and put everything it needs in the instructions", errRejected, resolved.Name)
			}
			definition.Model = resolved.Name
			model = &resolved
		}
	}
	if err := g.checkFiles(ctx, definition, model, conversationID); err != nil {
		return workers.Worker{}, err
	}
	var worker workers.Worker
	if conversationID != "" {
		worker, err = g.workers.CreateForConversation(ctx, definition, conversationID)
	} else {
		worker, err = g.workers.Create(ctx, definition)
	}
	if err == nil && g.notify != nil {
		g.notify()
	}
	return worker, err
}

// checkFiles makes sure every file handed to a worker belongs to the
// conversation and that the worker can use it: pictures need a model that
// reads images, and PDFs need a worker that can call read_result (not one-shot).
// A nil model means no worker-model catalog is configured: ownership and
// readiness are still checked, but the capability sub-checks that need the
// resolved model are skipped.
func (g *Gateway) checkFiles(ctx context.Context, def workers.Definition, model *appconfig.WorkerModel, conversationID string) error {
	if len(def.Attachments) == 0 {
		return nil
	}
	var uploads, library []string
	for _, id := range def.Attachments {
		if fileID, ok := strings.CutPrefix(id, runner.LibraryRefPrefix); ok {
			library = append(library, fileID)
		} else {
			uploads = append(uploads, id)
		}
	}
	if len(library) > 0 {
		if g.library == nil {
			return fmt.Errorf("%w: library files are not available", errRejected)
		}
		if model != nil && model.Mode == appconfig.ModeOneShot {
			return fmt.Errorf("%w: profile %q is one-shot and cannot read Library files; pick a profile that can use tools", errRejected, model.Name)
		}
		for _, id := range library {
			if err := g.library(ctx, id); err != nil {
				return fmt.Errorf("%w: library file %q is unknown or not ready; use a file_id from list_library or search", errRejected, excerptName(id))
			}
		}
	}
	if len(uploads) == 0 {
		return nil
	}
	if g.files == nil {
		return fmt.Errorf("%w: attachments are not available", errRejected)
	}
	files, err := g.files.InConversation(ctx, conversationID, uploads)
	if err != nil {
		return fmt.Errorf("%w: unknown attachment id; use the attachment_id from the message", errRejected)
	}
	for _, f := range files {
		switch {
		case model != nil && f.Kind == attachments.Image && !slices.Contains(model.Inputs, "image"):
			return fmt.Errorf("%w: profile %q cannot read images; pick a profile that lists image input", errRejected, model.Name)
		case model != nil && f.Kind == attachments.PDF && model.Mode == appconfig.ModeOneShot:
			return fmt.Errorf("%w: profile %q is one-shot and cannot read PDFs; pick a profile that can use tools", errRejected, model.Name)
		}
	}
	return nil
}

// Resume puts a worker that hit a limit (or was cut short by a restart) back in
// the queue with more room. It adds the extra amounts to what the worker had,
// or the configured defaults when none are given, never beyond the maximums.
func (g *Gateway) Resume(ctx context.Context, workerID string, extraCalls, extraSeconds int) (workers.Worker, error) {
	limits, err := g.currentLimits(ctx)
	if err != nil {
		return workers.Worker{}, err
	}
	if extraCalls < 0 || extraSeconds < 0 {
		return workers.Worker{}, fmt.Errorf("%w: extra limits cannot be negative", errRejected)
	}
	worker, err := g.workers.Get(ctx, workerID)
	if err != nil {
		return workers.Worker{}, err
	}
	extraCalls = firstPositive(extraCalls, firstPositive(limits.DefaultToolCalls, limits.MaxToolCalls))
	extraSeconds = firstPositive(extraSeconds, firstPositive(limits.DefaultSeconds, limits.MaxSeconds))
	calls := max(min(worker.Definition.MaxToolCalls+extraCalls, limits.MaxToolCalls), worker.Definition.MaxToolCalls)
	seconds := max(min(worker.Definition.MaxSeconds+extraSeconds, limits.MaxSeconds), worker.Definition.MaxSeconds)
	if calls == worker.Definition.MaxToolCalls && seconds == worker.Definition.MaxSeconds {
		return workers.Worker{}, fmt.Errorf("%w: worker is already at the configured maximum limits", errRejected)
	}
	resumed, err := g.workers.Resume(ctx, workerID, calls, seconds)
	if errors.Is(err, workers.ErrConflict) {
		return workers.Worker{}, fmt.Errorf("%w: only a worker that hit a limit or was interrupted can be resumed", errRejected)
	}
	if err == nil && g.notify != nil {
		g.notify()
	}
	return resumed, err
}

// firstPositive returns value when set, otherwise the fallback.
func firstPositive(value, fallback int) int {
	if value > 0 {
		return value
	}
	return fallback
}

// resolveModel maps a requested preset name to a configured worker model and
// returns its canonical name. An empty name returns an empty model: the
// resolver falls back to the worker role at run time, so no preset lookup or
// capability validation happens here.
func (g *Gateway) resolveModel(ctx context.Context, name string) (appconfig.WorkerModel, error) {
	if name == "" {
		return appconfig.WorkerModel{}, nil
	}
	model, err := g.models.ResolveWorkerModel(ctx, name)
	if errors.Is(err, appconfig.ErrNotFound) {
		return appconfig.WorkerModel{}, fmt.Errorf("%w: unknown worker model %q; choose a configured model name", errRejected, excerptName(name))
	}
	if err != nil {
		return appconfig.WorkerModel{}, fmt.Errorf("resolve worker model: %w", err)
	}
	if !appconfig.ProducesOutput(model.Capabilities) {
		return appconfig.WorkerModel{}, fmt.Errorf("%w: worker model %q does not support text, image or audio tasks", errRejected, model.Name)
	}
	if (slices.Contains(model.Capabilities, "image") || slices.Contains(model.Capabilities, "audio")) && model.Mode != appconfig.ModeOneShot {
		return appconfig.WorkerModel{}, fmt.Errorf("%w: worker model %q makes images or audio and must be one-shot", errRejected, model.Name)
	}
	return model, nil
}

// excerptName keeps model-supplied names short inside error messages.
func excerptName(name string) string {
	text, _ := excerpt(name, 64)
	return text
}

// WorkerModels lists the configured worker models with their capabilities.
// The first entry is the default. The list is bounded for use in prompts.
func (g *Gateway) WorkerModels(ctx context.Context) ([]WorkerModelInfo, error) {
	if g.models == nil {
		return nil, nil
	}
	list, err := g.models.AvailableWorkerModels(ctx)
	if err != nil {
		return nil, fmt.Errorf("list worker models: %w", err)
	}
	var infos []WorkerModelInfo
	for i, model := range list {
		if i >= maxWorkerModels {
			break
		}
		notes, _ := excerpt(model.Notes, 1000)
		info := WorkerModelInfo{Name: excerptName(model.Name), OneShot: model.Mode == appconfig.ModeOneShot, Notes: notes}
		for j, capability := range model.Capabilities {
			if j >= 16 {
				break
			}
			text, _ := excerpt(capability, 64)
			info.Capabilities = append(info.Capabilities, text)
		}
		info.Inputs = []string{"text"}
		for _, input := range model.Inputs {
			if input != "text" && len(info.Inputs) < 3 {
				info.Inputs = append(info.Inputs, input)
			}
		}
		infos = append(infos, info)
	}
	return infos, nil
}

// List returns a bounded page of worker summaries without full instructions.
func (g *Gateway) List(ctx context.Context, offset, limit int) ([]WorkerSummary, error) {
	if offset < 0 || limit < 1 || limit > maxWorkerList {
		return nil, errors.New("invalid worker page")
	}
	stored, err := g.workers.List(ctx, offset, limit)
	if err != nil {
		return nil, err
	}
	var summaries []WorkerSummary
	for _, worker := range stored {
		goal, truncated := excerpt(worker.Definition.Goal, maxGoalBytes)
		summaries = append(summaries, WorkerSummary{
			ID: worker.ID, Goal: goal, GoalTruncated: truncated,
			Status: worker.Status, StopRequested: worker.StopRequested,
			CreatedAt: worker.CreatedAt, UpdatedAt: worker.UpdatedAt,
		})
	}
	return summaries, nil
}

// Inspect returns worker state and a compact view of its final result.
func (g *Gateway) Inspect(ctx context.Context, workerID string) (WorkerView, error) {
	worker, err := g.workers.Get(ctx, workerID)
	if err != nil {
		return WorkerView{}, err
	}
	view := WorkerView{Worker: worker}
	if view.Stats, err = g.stats(ctx, worker); err != nil {
		return WorkerView{}, err
	}
	events, err := g.workers.Events(ctx, workerID, 0, maxInspectEvents+1)
	if err != nil {
		return WorkerView{}, fmt.Errorf("read worker events: %w", err)
	}
	if len(events) > maxInspectEvents {
		events, view.EventsMore = events[:maxInspectEvents], true
	}
	view.Events = events
	if worker.ResultID == "" {
		return view, nil
	}
	info, err := g.results.Info(ctx, worker.ResultID)
	if err != nil {
		return WorkerView{}, fmt.Errorf("read worker result: %w", err)
	}
	if info.TaskID != worker.ID {
		return WorkerView{}, errors.New("worker result belongs to a different task")
	}
	result := &ResultView{Info: info}
	if info.Incomplete || info.ChunkCount > 1 {
		result.RetrievalHint = "Read or search the stored result; check its incomplete and truncated flags."
	} else {
		inline := ""
		if info.ChunkCount == 1 {
			chunks, err := g.results.Read(ctx, info.ID, 1, 1)
			if err != nil {
				return WorkerView{}, fmt.Errorf("read inline result: %w", err)
			}
			if len(chunks) != 1 {
				return WorkerView{}, errors.New("result chunk is missing")
			}
			inline = chunks[0].Text
		}
		result.Inline = &inline
	}
	view.Result = result
	return view, nil
}

// stats gathers the live summary for one worker. A finished worker reports the
// time between its start and its last update, not the time since.
func (g *Gateway) stats(ctx context.Context, worker workers.Worker) (WorkerStats, error) {
	st := WorkerStats{MaxToolCalls: worker.Definition.MaxToolCalls, MaxSeconds: worker.Definition.MaxSeconds}
	var err error
	if st.ToolCalls, st.LastToolCall, err = g.workers.CallStats(ctx, worker.ID); err != nil {
		return st, err
	}
	if g.usage != nil {
		if st.ModelCalls, st.InputTokens, st.OutputTokens, err = g.usage(ctx, worker.ID); err != nil {
			return st, fmt.Errorf("read worker usage: %w", err)
		}
	}
	end := time.Now()
	if worker.Status != workers.Running && worker.Status != workers.Queued {
		end = worker.UpdatedAt
	}
	st.ElapsedSeconds = max(0, int(end.Sub(worker.CreatedAt).Seconds()))
	return st, nil
}

// Events returns a page of worker lifecycle events after an event ID.
func (g *Gateway) Events(ctx context.Context, workerID string, afterID int64, limit int) ([]workers.Event, error) {
	return g.workers.Events(ctx, workerID, afterID, limit)
}

// Logs returns a bounded page of worker call logs (tool calls, tool errors,
// model errors and reasoning). Details are redacted again with the current
// secrets and cut to a small size; secrets that were never registered cannot
// be caught, so the output is still untrusted data.
func (g *Gateway) Logs(ctx context.Context, workerID string, afterID int64, limit int) (LogPage, error) {
	if afterID < 0 || limit < 1 || limit > maxLogEntries {
		return LogPage{}, errors.New("invalid log page")
	}
	worker, err := g.workers.Get(ctx, workerID)
	if err != nil {
		return LogPage{}, err
	}
	stored, err := g.workers.CallLogs(ctx, workerID, afterID, limit+1)
	if err != nil {
		return LogPage{}, err
	}
	page := LogPage{WorkerID: worker.ID, Status: worker.Status, More: len(stored) > limit}
	if page.More {
		stored = stored[:limit]
	}
	var redactor *redact.Redactor
	if g.redactor != nil {
		redactor = g.redactor()
	}
	for _, entry := range stored {
		detail := entry.Detail
		if redactor != nil {
			if detail, err = redactor.Redact(detail); err != nil {
				detail = "[log detail withheld: redaction failed]"
			}
		}
		text, truncated := excerpt(detail, maxLogDetailBytes)
		page.Entries = append(page.Entries, LogEntry{
			ID: entry.ID, CreatedAt: entry.CreatedAt, Kind: entry.Kind,
			Name: entry.Name, Detail: text, DetailTruncated: truncated,
		})
		page.NextAfterID = entry.ID
	}
	return page, nil
}

// Guide queues guidance for an active worker.
func (g *Gateway) Guide(ctx context.Context, workerID, text string) (int64, error) {
	return g.workers.AddGuidance(ctx, workerID, text)
}

// Stop requests cancellation through the configured runner.
func (g *Gateway) Stop(ctx context.Context, workerID string) error {
	return g.runner.Stop(ctx, workerID)
}

// ResultInfo returns stored result metadata without loading its text.
func (g *Gateway) ResultInfo(ctx context.Context, resultID string) (results.Result, error) {
	return g.results.Info(ctx, resultID)
}

// ReadResult returns complete chunks up to a byte budget and provides a continuation.
func (g *Gateway) ReadResult(ctx context.Context, resultID string, start, count int) (ChunkPage, error) {
	if start < 1 || count < 1 || count > maxReadChunks {
		return ChunkPage{}, errors.New("invalid result page")
	}
	info, err := g.results.Info(ctx, resultID)
	if err != nil {
		return ChunkPage{}, err
	}
	chunks, err := g.results.Read(ctx, resultID, start, count)
	if err != nil {
		return ChunkPage{}, err
	}
	page := ChunkPage{Info: info}
	var bytes int
	expected := start
	for _, chunk := range chunks {
		if chunk.Number != expected {
			return ChunkPage{}, errors.New("result chunk is missing")
		}
		if bytes+len(chunk.Text) > maxReadBytes {
			break
		}
		bytes += len(chunk.Text)
		page.Chunks = append(page.Chunks, chunk)
		expected++
	}
	if len(page.Chunks) > 0 {
		next := page.Chunks[len(page.Chunks)-1].Number + 1
		if next <= info.ChunkCount {
			page.NextChunk = next
		}
	} else if len(chunks) > 0 {
		return ChunkPage{}, errors.New("result chunk exceeds read limit")
	} else if start <= info.ChunkCount {
		return ChunkPage{}, errors.New("result chunk is missing")
	}
	return page, nil
}

// meaningStatus reports the embedding status when the search layer can tell,
// and nil otherwise, so the agent is never given a guess.
func (g *Gateway) meaningStatus(ctx context.Context) *embed.MeaningStatus {
	r, ok := g.search.(MeaningReporter)
	if !ok {
		return nil
	}
	status := r.MeaningStatus(ctx)
	return &status
}

// SearchResults searches with the default mode (see SearchResultsMode).
func (g *Gateway) SearchResults(ctx context.Context, query string, offset, limit int) (SearchPage, error) {
	return g.SearchResultsMode(ctx, query, offset, limit, "")
}

// SearchResultsMode returns bounded excerpts and a continuation offset. mode is
// auto (empty), keyword, meaning or hybrid; without the search layer only
// keywords are available.
func (g *Gateway) SearchResultsMode(ctx context.Context, query string, offset, limit int, mode string) (SearchPage, error) {
	return g.searchResults(ctx, query, offset, limit, mode, nil, false)
}

// searchResults pages either all results or one origin, filtering before ranking.
func (g *Gateway) searchResults(ctx context.Context, query string, offset, limit int, mode string, upload *bool, items bool) (SearchPage, error) {
	if offset < 0 || limit < 1 || limit > maxSearchHits {
		return SearchPage{}, errors.New("invalid search page")
	}
	var page SearchPage
	if g.search != nil {
		scope := content.Scope{Everywhere: true}
		if upload != nil {
			scope.ResultTaskPrefix = attachments.UploadPrefix
			scope.ExcludeResultTaskPrefix = !*upload
		}
		var found embed.Page
		var err error
		if items {
			found, err = embed.SearchItems(ctx, g.search, query, scope, []string{results.Kind}, offset, limit, mode)
		} else {
			found, err = g.search.SearchMode(ctx, query, scope, []string{results.Kind}, offset, limit, mode)
		}
		if err != nil {
			return SearchPage{}, err
		}
		page = SearchPage{More: found.More, Mode: found.Mode, Note: found.Note}
		for _, h := range found.Hits {
			passage := h.Text
			if h.Passage != "" {
				passage = h.Passage
			}
			text, truncated := excerpt(passage, maxSnippetBytes)
			truncated = truncated || h.PassageTruncated
			page.Hits = append(page.Hits, SearchHit{ResultID: h.Item.Ref, ChunkNumber: h.Number, Excerpt: text, ExcerptTruncated: truncated})
		}
	} else {
		var chunks []results.Chunk
		var err error
		if upload == nil {
			chunks, err = g.results.Search(ctx, query, offset, limit+1)
		} else {
			chunks, err = g.results.SearchOrigin(ctx, query, offset, limit+1, *upload)
		}
		if err != nil {
			return SearchPage{}, err
		}
		page = SearchPage{More: len(chunks) > limit, Mode: "keyword"}
		if page.More {
			chunks = chunks[:limit]
		}
		for _, chunk := range chunks {
			text, truncated := excerpt(chunk.Text, maxSnippetBytes)
			page.Hits = append(page.Hits, SearchHit{
				ResultID: chunk.ResultID, ChunkNumber: chunk.Number,
				Excerpt: text, ExcerptTruncated: truncated,
			})
		}
	}
	if page.More {
		page.NextOffset = offset + len(page.Hits)
	}
	return page, nil
}

// excerpt limits text without cutting a UTF-8 character.
func excerpt(text string, limit int) (string, bool) {
	if len(text) <= limit {
		return text, false
	}
	end := limit
	for !utf8.RuneStart(text[end]) {
		end--
	}
	return text[:end], true
}
