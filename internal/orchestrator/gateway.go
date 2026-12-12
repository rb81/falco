// Package orchestrator exposes internal worker and result operations.
package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"time"
	"unicode/utf8"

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
)

// Limits bounds the per-worker limits an orchestrator may select.
type Limits struct {
	MaxToolCalls int
	MaxSeconds   int
}

// Gateway connects internal operations to a shared database and runner.
type Gateway struct {
	workers *workers.Store
	results *results.Store
	runner  *runner.Runner
	limits  Limits
}

// ResultView describes a result and includes small complete text inline.
type ResultView struct {
	Info          results.Result
	Inline        *string
	RetrievalHint string
}

// WorkerView combines worker state with its result when available.
type WorkerView struct {
	Worker workers.Worker
	Result *ResultView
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
}

// ChunkPage contains bounded result text and a continuation when needed.
type ChunkPage struct {
	Info      results.Result
	Chunks    []results.Chunk
	NextChunk int
}

// New connects stores and runner only when they use the same file-backed database.
func New(ctx context.Context, ws *workers.Store, rs *results.Store, run *runner.Runner, limits Limits) (*Gateway, error) {
	if ws == nil || rs == nil || run == nil ||
		limits.MaxToolCalls < 1 || limits.MaxToolCalls > workers.MaxToolCalls ||
		limits.MaxSeconds < 1 || limits.MaxSeconds > workers.MaxRunSeconds {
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
	return &Gateway{workers: ws, results: rs, runner: run, limits: limits}, nil
}

// Spawn queues a worker only when its requested limits fit the configured policy.
func (g *Gateway) Spawn(ctx context.Context, definition workers.Definition) (workers.Worker, error) {
	return g.spawn(ctx, definition, "")
}

// spawn applies policy and binds loop-created workers to their originating conversation.
func (g *Gateway) spawn(ctx context.Context, definition workers.Definition, conversationID string) (workers.Worker, error) {
	if definition.MaxToolCalls < 1 || definition.MaxToolCalls > g.limits.MaxToolCalls ||
		definition.MaxSeconds < 1 || definition.MaxSeconds > g.limits.MaxSeconds {
		return workers.Worker{}, errors.New("worker limits exceed configured policy")
	}
	if conversationID != "" {
		return g.workers.CreateForConversation(ctx, definition, conversationID)
	}
	return g.workers.Create(ctx, definition)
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

// Events returns a page of worker lifecycle events after an event ID.
func (g *Gateway) Events(ctx context.Context, workerID string, afterID int64, limit int) ([]workers.Event, error) {
	return g.workers.Events(ctx, workerID, afterID, limit)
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

// SearchResults returns bounded keyword excerpts and a continuation offset.
func (g *Gateway) SearchResults(ctx context.Context, query string, offset, limit int) (SearchPage, error) {
	if offset < 0 || limit < 1 || limit > maxSearchHits {
		return SearchPage{}, errors.New("invalid search page")
	}
	chunks, err := g.results.Search(ctx, query, offset, limit+1)
	if err != nil {
		return SearchPage{}, err
	}
	page := SearchPage{More: len(chunks) > limit}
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
