// This file runs the chat agent's document_create tool: it validates a typed
// document input, generates one file with internal/documents and saves it to
// the Library as a file the agent added, through the shared create flow in
// documents.Create. The Library is the only file store: the document service
// keeps no files of its own. Mistakes the model can correct come back as
// feedback; a saved file is reported with its ref marker.
package orchestrator

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"falco/internal/documents"
)

// librarySaver adapts the Library writer to documents.Saver.
type librarySaver struct{ w LibraryWriter }

func (s librarySaver) Save(ctx context.Context, name string, data []byte) (documents.SavedFile, error) {
	f, dup, err := s.w.AddFileForAgent(ctx, name, data)
	if err != nil {
		return documents.SavedFile{}, err
	}
	return documents.SavedFile{ID: f.ID, Name: f.Name, Status: f.Status, Author: f.Author, Duplicate: dup}, nil
}

// documentTool runs document_create through the shared create flow. The write
// is mutating once generation succeeded; refusals before that are feedback the
// model can act on.
func (l *Loop) documentTool(ctx context.Context, name string, raw []byte) (any, bool, error) {
	var a struct {
		Kind         string          `json:"kind"`
		Narrative    json.RawMessage `json:"narrative"`
		Workbook     json.RawMessage `json:"workbook"`
		Presentation json.RawMessage `json:"presentation"`
		Output       string          `json:"output"`
		Title        string          `json:"title"`
		Description  string          `json:"description"`
		Sheet        string          `json:"sheet"`
		Theme        string          `json:"theme"`
	}
	if err := decodeArgs(name, raw, &a); err != nil {
		return nil, false, err
	}
	w := l.libraryWriter()
	if w == nil {
		return nil, false, errors.New("unauthorized internal operation")
	}
	in, err := ParseDocumentInput(a.Kind, a.Narrative, a.Workbook, a.Presentation)
	if err != nil {
		return nil, false, libraryFeedback{err}
	}
	created, err := documents.Create(ctx, in, documents.Format(a.Output), documents.Options{Sheet: a.Sheet, Theme: a.Theme, Title: a.Title},
		documents.Meta{Title: a.Title, Description: a.Description}, librarySaver{w})
	if err != nil {
		var sidecar *documents.SidecarError
		if errors.As(err, &sidecar) {
			// The converted file is saved; report the partial write honestly.
			return nil, true, err
		}
		return documentFailure(err)
	}
	out := map[string]any{
		"file_id":  created.File.ID,
		"name":     created.File.Name,
		"status":   created.File.Status,
		"format":   string(created.Format),
		"fidelity": string(created.Fidelity),
		"marker":   fmt.Sprintf("![Library file](ref:file/%s)", created.File.ID),
		"note":     "Saved to the Library, marked as added by you; it is indexed in the background. Put the marker alone on a line in your reply, with one short sentence naming the format and any loss.",
	}
	if created.Rule != "" {
		out["projection_rule"] = created.Rule
	}
	if len(created.Warnings) > 0 {
		out["warnings"] = created.Warnings
	}
	if created.File.Duplicate {
		out["note"] = "A file with exactly these bytes already exists, so nothing new was added."
		out["existing_author"] = created.File.Author
	}
	if created.Source != nil {
		out["source_file_id"] = created.Source.ID
		out["source_name"] = created.Source.Name
		if created.Source.Duplicate {
			out["source_note"] = "A file with exactly this source already exists; it was kept as is."
		}
	}
	return out, true, nil
}

// ParseDocumentInput builds the input union from tool arguments, decoding the
// named member strictly: unknown fields are refused, and a member that does
// not match kind is an error rather than silently ignored. Shared by the chat
// agent's tool and the workers' file tools so both follow one flow.
func ParseDocumentInput(kind string, narrative, workbook, presentation json.RawMessage) (documents.Input, error) {
	var in documents.Input
	members := map[string]json.RawMessage{
		"narrative":    narrative,
		"workbook":     workbook,
		"presentation": presentation,
	}
	for other, raw := range members {
		if other != kind && len(raw) > 0 {
			return in, fmt.Errorf("kind is %q but a %s input was also given; give exactly one input matching kind", kind, other)
		}
	}
	raw := members[kind]
	if len(raw) == 0 {
		return in, fmt.Errorf("kind is %q but no %s input was given", kind, kind)
	}
	switch kind {
	case "narrative":
		var n documents.Narrative
		if err := decodeStrict(raw, &n); err != nil {
			return in, err
		}
		in.Narrative = &n
	case "workbook":
		var wb documents.Workbook
		if err := decodeStrict(raw, &wb); err != nil {
			return in, err
		}
		in.Workbook = &wb
	case "presentation":
		var p documents.Presentation
		if err := decodeStrict(raw, &p); err != nil {
			return in, err
		}
		in.Presentation = &p
	default:
		return in, fmt.Errorf("kind must be narrative, workbook or presentation")
	}
	return in, nil
}

// decodeStrict decodes one JSON member, rejecting unknown fields.
func decodeStrict(raw json.RawMessage, target any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(target); err != nil {
		return fmt.Errorf("invalid document input: %w", err)
	}
	return nil
}

// documentFailure turns a generation refusal into feedback (nothing was
// written, so the run goes on). Any other error is a fault.
func documentFailure(err error) (any, bool, error) {
	var fe *documents.FieldError
	if errors.As(err, &fe) || errors.Is(err, documents.ErrNoOp) || errors.Is(err, documents.ErrUnsupported) {
		return nil, false, libraryFeedback{err}
	}
	return nil, false, err
}
