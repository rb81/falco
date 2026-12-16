// This file gives a worker one reserved tool, read_result, to read back its own
// stored tool results a piece at a time. Without it a worker that lost a long
// result from its context could only repeat the original call.
package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"falco/internal/results"
)

// ReadResultTool is a core operation, never an external dispatcher alias.
const ReadResultTool = "read_result"

const (
	// maxReadChunks caps how many stored chunks one read returns.
	maxReadChunks = 5
	// maxReadBytes caps the text of one read, so a read never floods the context.
	maxReadBytes = 24 << 10
)

// readResult returns a page of one stored result of this worker. The result
// must belong to the worker: a worker can never read another task's results.
// The reply names the chunks shown and where to continue.
func (r *Runner) readResult(ctx context.Context, workerID string, args []byte) (string, error) {
	var in struct {
		ResultID string `json:"result_id"`
		Start    int    `json:"start"`
		Count    int    `json:"count"`
	}
	dec := json.NewDecoder(strings.NewReader(string(args)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil || in.ResultID == "" {
		return "", errors.New("read_result needs a result_id, and optionally start and count")
	}
	if in.Start == 0 {
		in.Start = 1
	}
	if in.Count == 0 {
		in.Count = 1
	}
	if in.Start < 1 || in.Count < 1 || in.Count > maxReadChunks {
		return "", fmt.Errorf("start must be 1 or more and count between 1 and %d", maxReadChunks)
	}
	info, err := r.results.Info(ctx, in.ResultID)
	if err != nil || !r.mayRead(ctx, workerID, info.TaskID) {
		return "", errors.New("that result is not available to you")
	}
	if in.Start > info.ChunkCount {
		return "", fmt.Errorf("that result has only %d parts", info.ChunkCount)
	}
	chunks, err := r.results.Read(ctx, in.ResultID, in.Start, in.Count)
	if err != nil {
		return "", errors.New("could not read that result")
	}
	return formatChunks(info, chunks), nil
}

// mayRead says whether a worker may read a result: its own, or the stored
// text of a file the agent handed to it (stored under "upload:<attachment id>").
func (r *Runner) mayRead(ctx context.Context, workerID, taskID string) bool {
	if taskID == workerID {
		return true
	}
	id, ok := strings.CutPrefix(taskID, "upload:")
	return ok && r.workers.HasAttachment(ctx, workerID, id)
}

// formatChunks joins chunks up to maxReadBytes, always keeping at least the
// first one, and ends with a line saying which parts were shown.
func formatChunks(info results.Result, chunks []results.Chunk) string {
	var text strings.Builder
	last := 0
	for i, chunk := range chunks {
		if i > 0 && text.Len()+len(chunk.Text) > maxReadBytes {
			break
		}
		text.WriteString(chunk.Text)
		last = chunk.Number
	}
	first := chunks[0].Number
	note := fmt.Sprintf("\n[Parts %d to %d of %d of result %s.", first, last, info.ChunkCount, info.ID)
	if last < info.ChunkCount {
		note += fmt.Sprintf(" To continue, call read_result with start %d.", last+1)
	}
	return text.String() + note + "]"
}
