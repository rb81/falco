// This file runs the chat agent's document_create tool: it validates a typed
// document input, generates one file with internal/documents and saves it to
// the Library as a file the agent added. The Library is the only file store:
// the document service keeps no files of its own. Mistakes the model can
// correct come back as feedback; a saved file is reported with its ref marker.
package orchestrator

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"falco/internal/documents"
)

// documentTool runs document_create. The write is mutating once generation
// succeeded; refusals before that are feedback the model can act on.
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
	}
	if err := decodeArgs(name, raw, &a); err != nil {
		return nil, false, err
	}
	w := l.libraryWriter()
	if w == nil {
		return nil, false, errors.New("unauthorized internal operation")
	}
	in, err := documentInput(a.Kind, a.Narrative, a.Workbook, a.Presentation)
	if err != nil {
		return nil, false, libraryFeedback{err}
	}
	if err := documents.ValidateMeta(documents.Meta{Title: a.Title, Description: a.Description}); err != nil {
		return nil, false, libraryFeedback{err}
	}
	res, err := documents.Generate(in, documents.Format(a.Output), documents.Options{Sheet: a.Sheet})
	if err != nil {
		return documentFailure(err)
	}
	f, dup, err := w.AddFileForAgent(ctx, documents.FileName(a.Title, res.Format), res.Bytes)
	if err != nil {
		return libraryWriteFailure(err)
	}
	out := map[string]any{
		"file_id":  f.ID,
		"name":     f.Name,
		"status":   f.Status,
		"format":   string(res.Format),
		"fidelity": string(res.Fidelity),
		"marker":   fmt.Sprintf("![Library file](ref:file/%s)", f.ID),
		"note":     "Saved to the Library, marked as added by you; it is indexed in the background. Put the marker alone on a line in your reply, with one short sentence naming the format and any loss.",
	}
	if res.Rule != "" {
		out["projection_rule"] = res.Rule
	}
	if len(res.Warnings) > 0 {
		out["warnings"] = res.Warnings
	}
	if dup {
		out["note"] = "A file with exactly these bytes already exists, so nothing new was added."
		out["existing_author"] = f.Author
	}
	// Save the original source alongside a converted format, paired by name,
	// so it stays editable next to the derived file.
	if src := documents.SidecarSource(in, res.Format); src != nil {
		sf, sdup, serr := w.AddFileForAgent(ctx, documents.FileName(a.Title, src.Format), []byte(src.Content))
		if serr != nil {
			// The converted file is already saved; report the sidecar failure
			// as an uncertain write so nothing claims nothing happened.
			return nil, true, serr
		}
		out["source_file_id"] = sf.ID
		out["source_name"] = sf.Name
		if sdup {
			out["source_note"] = "A file with exactly this source already exists; it was kept as is."
		}
	}
	return out, true, nil
}

// documentInput builds the input union from the member named by kind,
// decoding it strictly: unknown fields are refused, and a member that does
// not match kind is an error rather than silently ignored.
func documentInput(kind string, narrative, workbook, presentation json.RawMessage) (documents.Input, error) {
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
