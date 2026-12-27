// This file runs the save_artifact tool: it copies a generated image or audio
// file (an artifact of a worker started from this chat) into the owner's
// Library, so the media survives the chat it was made in. Nothing is saved
// automatically: chat-attached media dies with the chat unless the agent saves
// it here or the user saves it from the chat view. See docs/library.md.
package orchestrator

import (
	"context"
	"errors"

	"falco/internal/artifacts"
)

// saveArtifactTool copies one artifact into the Library, marked as added by
// the agent. An unknown or out-of-scope artifact id is a read-only mistake and
// comes back as feedback; a Library refusal the model can act on does too.
func (l *Loop) saveArtifactTool(ctx context.Context, conversationID string, raw []byte) (any, bool, error) {
	var a struct {
		ArtifactID string `json:"artifact_id"`
		Name       string `json:"name"`
	}
	if err := decodeArgs("save_artifact", raw, &a); err != nil {
		return nil, false, err
	}
	w := l.libraryWriter()
	if w == nil || l.artifacts == nil || conversationID == "" {
		return nil, false, errors.New("unauthorized internal operation")
	}
	// Only an artifact of a worker started from this conversation can be
	// saved: the same rule the chat view uses to show media markers.
	meta, data, err := l.artifacts.GetForConversation(ctx, conversationID, a.ArtifactID)
	if err != nil {
		return nil, false, err
	}
	name := a.Name
	if name == "" {
		name = meta.Alt
	}
	if name == "" {
		name = artifacts.FileName(meta.ID, meta.MIME)
	}
	f, dup, err := w.AddFileForAgent(ctx, name, data)
	if err != nil {
		return libraryWriteFailure(err)
	}
	out := map[string]any{"file_id": f.ID, "name": f.Name, "status": f.Status,
		"note": "Saved to the Library, marked as added by you. It stays there when this chat is deleted; media in a chat is otherwise not kept."}
	if dup {
		out["note"] = "A file with exactly these bytes is already in the Library, so nothing new was added."
		out["existing_author"] = f.Author
	}
	return out, true, nil
}
