// Tests for the shared create flow: generation, saving through a Saver, the
// source sidecar and its partial-failure error.
package documents

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// fakeSaver records saves and can fail a chosen call.
type fakeSaver struct {
	calls []string
	fail  int // 1-based call index to fail; 0 never fails
}

func (f *fakeSaver) Save(_ context.Context, name string, data []byte) (SavedFile, error) {
	f.calls = append(f.calls, name)
	if f.fail == len(f.calls) {
		return SavedFile{}, errors.New("save failed")
	}
	return SavedFile{ID: "id-" + name, Name: name, Status: "queued", Author: "agent"}, nil
}

func TestCreateSavesFileAndSidecar(t *testing.T) {
	saver := &fakeSaver{}
	in := Input{Narrative: &Narrative{Format: FormatMarkdown, Content: "# Hi\n\nbody"}}
	res, err := Create(context.Background(), in, FormatPDF, Options{}, Meta{Title: "report"}, saver)
	if err != nil {
		t.Fatal(err)
	}
	if len(saver.calls) != 2 || saver.calls[0] != "report.pdf" || saver.calls[1] != "report.md" {
		t.Fatalf("saves: %v", saver.calls)
	}
	if res.File.Name != "report.pdf" || res.Source == nil || res.Source.Name != "report.md" {
		t.Fatalf("unexpected result: %+v", res)
	}
	if res.Format != FormatPDF {
		t.Fatalf("format: %v", res.Format)
	}
}

func TestCreateWithoutSidecar(t *testing.T) {
	saver := &fakeSaver{}
	in := Input{Narrative: &Narrative{Format: FormatMarkdown, Content: "a\nb"}}
	res, err := Create(context.Background(), in, FormatCSV, Options{}, Meta{}, saver)
	if err != nil {
		t.Fatal(err)
	}
	if len(saver.calls) != 1 || res.Source != nil {
		t.Fatalf("text output must not save a sidecar: %v %+v", saver.calls, res)
	}
	if saver.calls[0] != "document.csv" {
		t.Fatalf("fallback name: %v", saver.calls)
	}
}

func TestCreateSidecarFailure(t *testing.T) {
	saver := &fakeSaver{fail: 2}
	in := Input{Narrative: &Narrative{Format: FormatMarkdown, Content: "# Hi"}}
	_, err := Create(context.Background(), in, FormatPDF, Options{}, Meta{Title: "report"}, saver)
	var sidecar *SidecarError
	if !errors.As(err, &sidecar) {
		t.Fatalf("err=%v, want SidecarError", err)
	}
	if sidecar.File.Name != "report.pdf" {
		t.Fatalf("partial write must name the saved file: %+v", sidecar.File)
	}
}

func TestCreateRefusalsSaveNothing(t *testing.T) {
	saver := &fakeSaver{}
	// Invalid meta.
	in := Input{Narrative: &Narrative{Format: FormatText, Content: "hi"}}
	if _, err := Create(context.Background(), in, FormatCSV, Options{}, Meta{Title: strings.Repeat("t", MaxTitleBytes+1)}, saver); err == nil {
		t.Fatal("over-long title accepted")
	}
	// Invalid input.
	bad := Input{Narrative: &Narrative{Format: FormatText, Content: "\x00"}}
	if _, err := Create(context.Background(), bad, FormatCSV, Options{}, Meta{}, saver); err == nil {
		t.Fatal("invalid input accepted")
	}
	// No-op output.
	md := Input{Narrative: &Narrative{Format: FormatMarkdown, Content: "hi"}}
	if _, err := Create(context.Background(), md, FormatMarkdown, Options{}, Meta{}, saver); !errors.Is(err, ErrNoOp) {
		t.Fatalf("no-op: %v", err)
	}
	if len(saver.calls) != 0 {
		t.Fatalf("refused creates saved files: %v", saver.calls)
	}
}

// TestCreateRefusesBadSheetNameBeforeAnySave checks that a workbook whose
// sheet name the XLSX writer rejects (like "a:b") is refused at validation
// with a field path, before anything is saved — the sidecar XLSX could not be
// generated after the main file was already stored.
func TestCreateRefusesBadSheetNameBeforeAnySave(t *testing.T) {
	saver := &fakeSaver{}
	w := validWorkbook()
	w.Sheets[0].Name = "a:b"
	_, err := Create(context.Background(), Input{Workbook: w}, FormatPDF, Options{}, Meta{Title: "report"}, saver)
	var fe *FieldError
	if !errors.As(err, &fe) || !strings.Contains(fe.Field, "sheets[0].name") {
		t.Fatalf("err=%v, want FieldError naming the sheet", err)
	}
	if len(saver.calls) != 0 {
		t.Fatalf("refused create saved files: %v", saver.calls)
	}
}

// TestCreateSidecarGenerationFailureIsSidecarError checks that when the
// sidecar cannot be generated (here: the presentation's PPTX sidecar refuses
// slide overflow that the PDF handout itself allows), Create wraps the
// SidecarFor error in SidecarError — a mutating/partial-write classification
// — and not a bare FieldError that callers would read as "nothing written".
// The sidecar is generated before the main file is saved, so nothing is
// stored in this case.
func TestCreateSidecarGenerationFailureIsSidecarError(t *testing.T) {
	saver := &fakeSaver{}
	long := strings.Repeat("word ", 400) // fits the PDF handout, not a slide
	p := &Presentation{Slides: []Slide{{Blocks: []Block{{Type: BlockParagraph, Text: long}}}}}
	_, err := Create(context.Background(), Input{Presentation: p}, FormatPDF, Options{}, Meta{Title: "deck"}, saver)
	var sidecar *SidecarError
	if !errors.As(err, &sidecar) {
		t.Fatalf("err=%v (%T), want SidecarError so the write classifies as partial", err, err)
	}
	if len(saver.calls) != 0 {
		t.Fatalf("sidecar is generated before the main save, so nothing should be stored: %v", saver.calls)
	}
}
