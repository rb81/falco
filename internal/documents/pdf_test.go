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
	// Markdown renders formatted: projected with the markdown-report rule.
	res, err := Generate(narrativeIn(FormatMarkdown, "# Title\n\nbody text\n"), FormatPDF, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(res.Bytes, []byte("%PDF-")) {
		t.Fatal("output is not a PDF")
	}
	if res.Fidelity != FidelityProjected || res.Rule != "markdown-report" || len(res.Warnings) != 1 {
		t.Fatalf("unexpected result: %+v", res)
	}
	// The rendered text layer carries the words without Markdown markers.
	text := roundTrip(t, res.Bytes, docconv.PDF)
	if !strings.Contains(text, "Title") || !strings.Contains(text, "body text") {
		t.Fatalf("rendered text missing content: %q", text)
	}
	if strings.Contains(text, "# Title") {
		t.Fatalf("Markdown markers still visible in rendered PDF: %q", text)
	}

	// Plain text stays a plain full-fidelity report.
	res, err = Generate(narrativeIn(FormatText, "plain body"), FormatPDF, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Fidelity != FidelityFull || len(res.Warnings) != 0 {
		t.Fatalf("unexpected result: %+v", res)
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
	// Directly exercise the page cap: more ops than fit in MaxPDFPages.
	th := Themes[DefaultThemeName]
	ops := make([]pdfOp, 0, MaxPDFPages*60)
	for i := 0; i < MaxPDFPages*60; i++ {
		ops = append(ops, pdfOp{kind: "text", spans: plainSpan(strings.Repeat("line ", 10)), size: th.Body})
	}
	if _, err := renderPDF(ops, th, ""); err == nil {
		t.Fatal("over-page-cap PDF accepted")
	}
}

func TestSidecarFor(t *testing.T) {
	n := narrativeIn(FormatMarkdown, "# Hi")
	// Narrative converted to a non-text format keeps its source.
	sc, err := SidecarFor(n, FormatPDF, Options{})
	if err != nil || sc == nil || sc.Format != FormatMarkdown {
		t.Fatalf("narrative to PDF sidecar: %+v %v", sc, err)
	}
	// Text-format outputs need no sidecar.
	if sc, _ := SidecarFor(n, FormatCSV, Options{}); sc != nil {
		t.Fatal("text-format output should not have a sidecar")
	}
	// A workbook converted to PDF gets a native XLSX sidecar; to XLSX itself, none.
	wb := Input{Workbook: validWorkbook()}
	sc, err = SidecarFor(wb, FormatPDF, Options{})
	if err != nil || sc == nil || sc.Format != FormatXLSX || !zipHasPart(sc.Bytes, "xl/workbook.xml") {
		t.Fatalf("workbook to PDF sidecar: %+v %v", sc, err)
	}
	if sc, _ := SidecarFor(wb, FormatXLSX, Options{}); sc != nil {
		t.Fatal("workbook to XLSX is the source itself; no sidecar")
	}
	// A presentation converted to PDF gets a native PPTX sidecar.
	pr := Input{Presentation: validPresentation()}
	sc, err = SidecarFor(pr, FormatPDF, Options{})
	if err != nil || sc == nil || sc.Format != FormatPPTX || !zipHasPart(sc.Bytes, "ppt/presentation.xml") {
		t.Fatalf("presentation to PDF sidecar: %+v %v", sc, err)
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

// TestSidecarForUsesCallerTheme checks that a generated sidecar is rendered in
// the caller's theme (Options.Theme), not always the default: the plain preset
// styles the sidecar XLSX without the default header fill.
func TestSidecarForUsesCallerTheme(t *testing.T) {
	wb := Input{Workbook: validWorkbook()}
	def, err := SidecarFor(wb, FormatPDF, Options{})
	if err != nil || def == nil {
		t.Fatalf("default sidecar: %v %v", def, err)
	}
	if styles := readZipPart(t, def.Bytes, "xl/styles.xml"); !strings.Contains(styles, "ECEFFF") {
		t.Error("default-theme sidecar XLSX missing the accent-soft header fill")
	}
	plain, err := SidecarFor(wb, FormatPDF, Options{Theme: "plain"})
	if err != nil || plain == nil {
		t.Fatalf("plain sidecar: %v %v", plain, err)
	}
	if styles := readZipPart(t, plain.Bytes, "xl/styles.xml"); strings.Contains(styles, "ECEFFF") {
		t.Error("plain-theme sidecar XLSX still carries the default header fill")
	}
	// The same for a presentation's PPTX sidecar: the table header fill is
	// the accent-soft colour in the default theme and absent in plain.
	pr := Input{Presentation: validPresentation()}
	pr.Presentation.Slides[0].Blocks = append(pr.Presentation.Slides[0].Blocks,
		Block{Type: BlockTable, Header: true, Table: [][]string{{"h"}, {"v"}}})
	defP, err := SidecarFor(pr, FormatPDF, Options{})
	if err != nil || defP == nil {
		t.Fatalf("default pptx sidecar: %v %v", defP, err)
	}
	if slide := readZipPart(t, defP.Bytes, "ppt/slides/slide1.xml"); !strings.Contains(slide, "ECEFFF") {
		t.Error("default-theme sidecar PPTX slide missing the accent-soft header fill")
	}
	plainP, err := SidecarFor(pr, FormatPDF, Options{Theme: "plain"})
	if err != nil || plainP == nil {
		t.Fatalf("plain pptx sidecar: %v %v", plainP, err)
	}
	if slide := readZipPart(t, plainP.Bytes, "ppt/slides/slide1.xml"); strings.Contains(slide, "ECEFFF") {
		t.Error("plain-theme sidecar PPTX slide still carries the default header fill")
	}
}
