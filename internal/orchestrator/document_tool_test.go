// Tests for the document_create tool: generation saved into the Library as an
// agent file, refusals that come back as feedback, strict decoding, and the
// tool staying hidden without a Library.
package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"falco/internal/library"
)

// TestDocumentCreateTool checks a narrative becomes a CSV saved in the
// Library, and that refusals come back as feedback rather than faults.
func TestDocumentCreateTool(t *testing.T) {
	ctx := context.Background()
	f := newRealFixture(t)
	lib := library.New(f.loop.db)
	f.loop.library = lib
	call := func(args string) (string, bool, error) {
		return f.loop.dispatchForConversation(ctx, f.conv, "document_create", []byte(args))
	}

	// A Markdown table becomes a CSV file in the Library, agent-authored.
	out, mutating, err := call(`{"kind":"narrative","narrative":{"format":"markdown","content":"| A | B |\n| --- | --- |\n| x | 1 |\n"},"output":"csv","title":"report"}`)
	if err != nil || !mutating {
		t.Fatalf("create: %s %v %v", out, mutating, err)
	}
	for _, want := range []string{`"marker"`, "ref:file/", `"format":"csv"`, `"fidelity":"projected"`, `"projection_rule":"first-markdown-table"`, "report.csv"} {
		if !strings.Contains(out, want) {
			t.Fatalf("output missing %q: %s", want, out)
		}
	}
	files, _ := lib.List(ctx, library.Visible{All: true}, 0, 20)
	found := false
	for _, file := range files {
		if file.Name == "report.csv" && file.Author == library.AuthorAgent {
			found = true
		}
	}
	if !found {
		t.Fatalf("no agent-authored report.csv in the Library: %+v", files)
	}

	// A workbook with several sheets needs a named sheet for CSV.
	wb := `{"kind":"workbook","workbook":{"sheets":[{"name":"One","rows":[[{"type":"string","text":"a"}]]},{"name":"Two","rows":[[{"type":"number","number":2}]]}]},"output":"csv"}`
	out, mutating, err = call(wb)
	var fb libraryFeedback
	if !errors.As(err, &fb) || mutating {
		t.Fatalf("unnamed sheet must be feedback, not a fault: %v %v", out, mutating)
	}
	out, _, err = call(`{"kind":"workbook","workbook":{"sheets":[{"name":"One","rows":[[{"type":"string","text":"a"}]]},{"name":"Two","rows":[[{"type":"number","number":2}]]}]},"output":"csv","sheet":"Two"}`)
	if err != nil {
		t.Fatalf("named sheet: %s %v", out, err)
	}
	// The saved CSV holds sheet Two's rows; read it back from the Library
	// (the tool output itself carries no content, only the file id).
	var created struct {
		FileID string `json:"file_id"`
	}
	if err := json.Unmarshal([]byte(out), &created); err != nil || created.FileID == "" {
		t.Fatalf("named sheet output has no file id: %s", out)
	}
	_, data, err := lib.Original(ctx, created.FileID)
	if err != nil {
		t.Fatalf("read saved csv: %v", err)
	}
	if !strings.Contains(string(data), "2") || strings.Contains(string(data), "a") {
		t.Fatalf("named sheet csv has wrong content: %q", data)
	}

	// A presentation becomes Markdown.
	out, _, err = call(`{"kind":"presentation","presentation":{"title":"Deck","slides":[{"blocks":[{"type":"title","text":"Hi"}]}]},"output":"markdown","title":"deck"}`)
	if err != nil || !strings.Contains(out, "deck.md") {
		t.Fatalf("presentation: %s %v", out, err)
	}

	// Refusals come back as feedback, never as faults, and write nothing.
	before, _ := lib.List(ctx, library.Visible{All: true}, 0, 50)
	for _, args := range []string{
		`{"kind":"narrative","narrative":{"format":"markdown","content":"hi"},"output":"markdown"}`,                 // no-op
		`{"kind":"narrative","narrative":{"format":"markdown","content":"hi"},"output":"odt"}`,                      // unsupported format
		`{"kind":"narrative","narrative":{"format":"text","content":"hi","extra":1},"output":"csv"}`,                // unknown field
		`{"kind":"narrative","narrative":{"format":"text","content":"hi"},"workbook":{"sheets":[]},"output":"csv"}`, // mismatched member
		`{"kind":"narrative","output":"csv"}`, // missing member
		`{"kind":"workbook","workbook":{"sheets":[{"name":"S","rows":[[{"type":"formula","formula":{"op":"SUM","args":[{"range":"A1:A2"}]}}]]}]},"output":"csv"}`, // formula cell
	} {
		_, mutating, err := call(args)
		if !errors.As(err, &fb) || mutating {
			t.Fatalf("args %s: err=%v mutating=%v, want feedback", args, err, mutating)
		}
	}
	after, _ := lib.List(ctx, library.Visible{All: true}, 0, 50)
	if len(after) != len(before) {
		t.Fatalf("refused calls wrote files: before %d after %d", len(before), len(after))
	}
}

// TestDocumentCreateHiddenWithoutLibrary checks the tool is neither offered
// nor run when the loop has no Library writer.
func TestDocumentCreateHiddenWithoutLibrary(t *testing.T) {
	f := newRealFixture(t)
	f.loop.library = nil
	tools, err := f.loop.tools(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range tools {
		if tool.Name == "document_create" {
			t.Fatal("offered document_create without a library")
		}
	}
	_, _, err = f.loop.dispatchForConversation(context.Background(), f.conv, "document_create",
		[]byte(`{"kind":"narrative","narrative":{"format":"text","content":"hi"},"output":"csv"}`))
	if err == nil {
		t.Fatal("document_create ran without a library")
	}
}

// TestDocumentCreatePDFSidecar checks a narrative converted to PDF saves both
// the derived file and its name-paired source sidecar in the Library.
func TestDocumentCreatePDFSidecar(t *testing.T) {
	ctx := context.Background()
	f := newRealFixture(t)
	lib := library.New(f.loop.db)
	f.loop.library = lib
	out, mutating, err := f.loop.dispatchForConversation(ctx, f.conv, "document_create",
		[]byte(`{"kind":"narrative","narrative":{"format":"markdown","content":"# Report\n\nbody"},"output":"pdf","title":"report"}`))
	if err != nil || !mutating {
		t.Fatalf("create pdf: %s %v %v", out, mutating, err)
	}
	for _, want := range []string{`"format":"pdf"`, "report.pdf", `"source_name":"report.md"`, `"source_file_id"`} {
		if !strings.Contains(out, want) {
			t.Fatalf("output missing %q: %s", want, out)
		}
	}
	files, _ := lib.List(ctx, library.Visible{All: true}, 0, 20)
	names := map[string]string{}
	for _, file := range files {
		names[file.Name] = file.Author
	}
	if names["report.pdf"] != library.AuthorAgent || names["report.md"] != library.AuthorAgent {
		t.Fatalf("expected agent-authored report.pdf and report.md, got %v", names)
	}
}

// TestDocumentCreateSidecarFailureIsMutating checks that when the source
// sidecar cannot be generated (here: the presentation's PPTX sidecar refuses
// slide overflow that the PDF handout itself allows), the tool reports a
// mutating fault naming the sidecar — a partial write — and never feedback
// that would tell the model nothing was written.
func TestDocumentCreateSidecarFailureIsMutating(t *testing.T) {
	ctx := context.Background()
	f := newRealFixture(t)
	lib := library.New(f.loop.db)
	f.loop.library = lib
	long := strings.Repeat("word ", 400) // fits the PDF handout, not a slide
	args := fmt.Sprintf(`{"kind":"presentation","presentation":{"slides":[{"blocks":[{"type":"paragraph","text":%q}]}]},"output":"pdf","title":"deck"}`, long)
	out, mutating, err := f.loop.dispatchForConversation(ctx, f.conv, "document_create", []byte(args))
	if err == nil || !mutating {
		t.Fatalf("out=%s mutating=%v err=%v, want a mutating fault", out, mutating, err)
	}
	var fb libraryFeedback
	if errors.As(err, &fb) {
		t.Fatalf("sidecar failure came back as non-mutating feedback: %v", err)
	}
	if !strings.Contains(err.Error(), "sidecar") {
		t.Fatalf("error should name the sidecar: %v", err)
	}
	// The sidecar is generated before the main file is saved, so no new file
	// appears in the Library.
	before, _ := lib.List(ctx, library.Visible{All: true}, 0, 50)
	if _, _, err := f.loop.dispatchForConversation(ctx, f.conv, "document_create", []byte(args)); err == nil {
		t.Fatal("expected the sidecar failure again")
	}
	after, _ := lib.List(ctx, library.Visible{All: true}, 0, 50)
	if len(after) != len(before) {
		t.Fatalf("files were saved despite the sidecar failure: before %d after %d", len(before), len(after))
	}
}
