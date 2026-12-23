// This file runs the chat agent's Library write tools: write_library adds a
// text file, edit_library changes a file the agent added, and delete_library
// removes one. The agent may only change its own files; deleting any other
// file files a request the owner must approve, so nothing the owner added
// disappears on the agent's word alone.
package orchestrator

import (
	"context"
	"errors"

	"falco/internal/library"
)

// LibraryWriter is what the Library store offers the write tools. A Library
// that does not implement it leaves them out of the agent's tool list.
type LibraryWriter interface {
	AddForAgent(ctx context.Context, name, text string) (library.File, bool, error)
	// AddFileForAgent saves a generated file of any supported format.
	AddFileForAgent(ctx context.Context, name string, data []byte) (library.File, bool, error)
	EditForAgent(ctx context.Context, id, name, text string) (library.AgentEditResult, error)
	// EditLinesForAgent applies targeted line rewrites and deletions.
	EditLinesForAgent(ctx context.Context, id string, edits []library.LineEdit) (library.AgentEditResult, error)
	DeleteForAgent(ctx context.Context, id string) (library.AgentDeleteResult, error)
}

// libraryFeedback marks a Library write error the model can fix. It is
// reported back to the model instead of ending the run.
type libraryFeedback struct{ err error }

func (e libraryFeedback) Error() string { return e.err.Error() }
func (e libraryFeedback) Unwrap() error { return e.err }

// libraryWriter returns the write side of the Library, or nil if there is none.
func (l *Loop) libraryWriter() LibraryWriter {
	if l.library == nil {
		return nil
	}
	w, _ := l.library.(LibraryWriter)
	return w
}

// libraryWriteTool runs one of the three write tools. Mistakes the model can
// correct come back as feedback; anything else counts as an uncertain write.
func (l *Loop) libraryWriteTool(ctx context.Context, name string, raw []byte) (any, bool, error) {
	var a struct {
		FileID  string `json:"file_id"`
		Name    string `json:"name"`
		Content string `json:"content"`
	}
	if err := decodeArgs(name, raw, &a); err != nil {
		return nil, false, err
	}
	w := l.libraryWriter()
	if w == nil {
		return nil, false, errors.New("unauthorized internal operation")
	}
	switch name {
	case "write_library":
		f, dup, err := w.AddForAgent(ctx, a.Name, a.Content)
		if err != nil {
			return libraryWriteFailure(err)
		}
		out := map[string]any{"file_id": f.ID, "name": f.Name, "status": f.Status, "note": "It is indexed in the background; read_library works once its status is ready."}
		if dup {
			out["note"] = "A file with exactly this content already exists, so nothing new was added."
			out["existing_author"] = f.Author
		}
		return out, true, nil
	case "edit_library":
		res, err := w.EditForAgent(ctx, a.FileID, a.Name, a.Content)
		if err != nil {
			return libraryWriteFailure(err)
		}
		if res.Request != nil {
			return map[string]any{"edited": false, "waiting_for_owner": true, "note": "You did not add this file, so the owner must approve the edit. It is unchanged until they do; say so and do not ask again."}, true, nil
		}
		f := res.File
		return map[string]any{"file_id": f.ID, "name": f.Name, "status": f.Status, "note": "Re-indexing in the background."}, true, nil
	default:
		res, err := w.DeleteForAgent(ctx, a.FileID)
		if err != nil {
			return libraryWriteFailure(err)
		}
		if res.Deleted {
			return map[string]any{"deleted": true}, true, nil
		}
		return map[string]any{"deleted": false, "waiting_for_owner": true, "note": "You did not add this file, so the owner must approve its deletion. It is still in the Library."}, true, nil
	}
}

// libraryWriteFailure turns a refusal the model can act on into feedback (not
// a mutation, so the run goes on). Any other error is a fault: the write's
// outcome is uncertain, so it is reported as mutating.
func libraryWriteFailure(err error) (any, bool, error) {
	for _, known := range []error{library.ErrInvalid, library.ErrNotText, library.ErrSameContent,
		library.ErrNotFound, library.ErrTooLarge, library.ErrQuota, library.ErrFull, library.ErrTooManyRequests,
		library.ErrRequestTooLarge} {
		if errors.Is(err, known) {
			return nil, false, libraryFeedback{err}
		}
	}
	return nil, true, err
}
