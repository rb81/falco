// Tests for PDF generation: narrative reports, workbook and presentation
// handouts with their warnings, the formula refusal and the page cap.
package documents

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"falco/internal/docconv"
)

func TestGeneratePDFNarrative(t *testing.T) {
	// Markdown keeps its text whole, markers visible, with a warning.
	res, err := Generate(narrativeIn(FormatMarkdown, "# Title\n\nbody text\n"), FormatPDF, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(res.Bytes, []byte("%PDF-")) {
		t.Fatal("output is not a PDF")
	}
	if res.Fidelity != FidelityFull || len(res.Warnings) != 1 {
		t.Fatalf("unexpected fidelity/warnings: %+v", res)
	}

	// Plain text needs no marker warning.
	res, err = Generate(narrativeIn(FormatText, "plain body"), FormatPDF, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Warnings) != 0 {
		t.Fatalf("unexpected warnings: %v", res.Warnings)
	}

	// Unicode renders through the embedded font.
	res, err = Generate(narrativeIn(FormatText, "Marhaba — مرحبا — Γειά"), FormatPDF, Options{})
	if err != nil || !bytes.HasPrefix(res.Bytes, []byte("%PDF-")) {
		t.Fatalf("unicode PDF: %v", err)
	}
}

func TestGeneratePDFHandouts(t *testing.T) {
	// Workbook becomes a content-only handout.
	res, err := Generate(Input{Workbook: validWorkbook()}, FormatPDF, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Rule != "content-handout" || res.Fidelity != FidelityProjected || len(res.Warnings) == 0 {
		t.Fatalf("unexpected handout result: %+v", res)
	}
	// Content streams are compressed and font-encoded, so unit tests check
	// structure; opening the file in a real viewer is the owner-run gate.
	if !bytes.HasPrefix(res.Bytes, []byte("%PDF-")) || !bytes.Contains(res.Bytes, []byte("%%EOF")) ||
		!bytes.Contains(res.Bytes, []byte("/Type /Page")) {
		t.Fatal("handout is not a structurally valid PDF")
	}

	// Formula cells are refused, with the cell named.
	w := validWorkbook()
	w.Sheets[0].Rows = [][]Cell{{{Type: CellFormula, Formula: &Formula{Op: "SUM", Args: []FormulaArg{{Range: "A1:A2"}}}}}}
	if _, err := Generate(Input{Workbook: w}, FormatPDF, Options{}); err == nil {
		t.Fatal("formula cell in PDF handout accepted")
	}

	// Presentation becomes a handout too.
	res, err = Generate(Input{Presentation: validPresentation()}, FormatPDF, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Rule != "content-handout" || !bytes.HasPrefix(res.Bytes, []byte("%PDF-")) {
		t.Fatalf("unexpected presentation handout: %+v", res)
	}
}

func TestRenderPDFPageCap(t *testing.T) {
	// Directly exercise the page cap: more paragraphs than fit in MaxPDFPages.
	paragraphs := make([]string, 0, MaxPDFPages*60)
	for i := 0; i < MaxPDFPages*60; i++ {
		paragraphs = append(paragraphs, strings.Repeat("line ", 10))
	}
	if _, err := renderPDF(paragraphs); err == nil {
		t.Fatal("over-page-cap PDF accepted")
	}
}

func TestSidecarSource(t *testing.T) {
	n := narrativeIn(FormatMarkdown, "# Hi")
	if SidecarSource(n, FormatPDF) == nil {
		t.Fatal("narrative to PDF should have a sidecar source")
	}
	if SidecarSource(n, FormatCSV) != nil {
		t.Fatal("text-format output should not have a sidecar")
	}
	if SidecarSource(Input{Workbook: validWorkbook()}, FormatPDF) != nil {
		t.Fatal("workbook input should not have a sidecar yet")
	}
}

// TestPDFRoundTrip checks a generated PDF is detected as PDF and its text
// layer extracts through the Library's own converter, so generated files are
// searchable like any uploaded one.
func TestPDFRoundTrip(t *testing.T) {
	res, err := Generate(narrativeIn(FormatMarkdown, "# Report\n\nQuarterly numbers look good."), FormatPDF, Options{})
	if err != nil {
		t.Fatal(err)
	}
	format, err := docconv.Detect(res.Bytes)
	if err != nil || format != docconv.PDF {
		t.Fatalf("detect: %v %v", format, err)
	}
	out, err := docconv.Convert(context.Background(), res.Bytes)
	if err != nil {
		t.Fatalf("convert: %v", err)
	}
	if !strings.Contains(out.Text, "Quarterly numbers look good") {
		t.Fatalf("text layer missing content: %q", out.Text)
	}
}
