// This file runs the chat agent's line tools for Library text files:
// read_file_lines returns a 1-based line range of a file's original content,
// and edit_file_lines applies targeted line rewrites and deletions. Line
// edits follow the Library's ownership rules: a file the agent added changes
// at once; any other file files a request that waits for the owner.
package orchestrator

import (
	"context"
	"errors"

	"falco/internal/library"
)

// readFileLinesTool runs read_file_lines. Defaults: start 1, count 50.
func (l *Loop) readFileLinesTool(ctx context.Context, conversationID string, raw []byte) (any, error) {
	var a struct {
		FileID string `json:"file_id"`
		Start  int    `json:"start"`
		Count  int    `json:"count"`
	}
	if err := decodeArgs("read_file_lines", raw, &a); err != nil {
		return nil, err
	}
	if a.Start == 0 {
		a.Start = 1
	}
	if a.Count == 0 {
		a.Count = 50
	}
	v, err := l.libraryVisible(ctx, conversationID)
	if err != nil {
		return nil, err
	}
	return l.library.ReadLines(ctx, v, a.FileID, a.Start, a.Count)
}

// editFileLinesTool runs edit_file_lines. Mistakes the model can correct come
// back as feedback; anything else counts as an uncertain write.
func (l *Loop) editFileLinesTool(ctx context.Context, name string, raw []byte) (any, bool, error) {
	var a struct {
		FileID string             `json:"file_id"`
		Edits  []library.LineEdit `json:"edits"`
	}
	if err := decodeArgs(name, raw, &a); err != nil {
		return nil, false, err
	}
	w := l.libraryWriter()
	if w == nil {
		return nil, false, errors.New("unauthorized internal operation")
	}
	res, err := w.EditLinesForAgent(ctx, a.FileID, a.Edits)
	if err != nil {
		return libraryWriteFailure(err)
	}
	if res.Request != nil {
		return map[string]any{"edited": false, "waiting_for_owner": true, "note": "You did not add this file, so the owner must approve the edit. It is unchanged until they do; say so and do not ask again."}, true, nil
	}
	f := res.File
	return map[string]any{"file_id": f.ID, "name": f.Name, "status": f.Status, "note": "Re-indexing in the background."}, true, nil
}
