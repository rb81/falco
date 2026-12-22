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
