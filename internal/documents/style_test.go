// Golden structural tests for the document profile: every binary format must
// carry the parts and markup that make it look right and open cleanly in real
// applications — DOCX styles/numbering/table properties/hyperlinks, PPTX
// placeholders and real table objects, PDF footer and outline, XLSX styling —
// plus the package-level gates (well-formed parts, content types).
package documents

import (
	"bytes"
	"errors"
	"regexp"
	"strings"
	"testing"

	"falco/internal/docconv"
)

// richMD exercises every block and span kind across the formats.
const richMD = `# Report

Intro with **bold**, *italic*, ` + "`code`" + `, ~~gone~~ and a [link](https://example.com) plus https://auto.example.

- one
- two
  - nested
1. first
2. second

- [ ] todo
- [x] done

> a quote
> with two lines

` + "```go" + `
fmt.Println("hi")
` + "```" + `

---

| Name | Qty | Note |
| :--- | ---: | :---: |
| a | 1 | x |
| b | 22 | y |
`

func TestDOCXProfile(t *testing.T) {
	res, err := Generate(narrativeIn(FormatMarkdown, richMD), FormatDOCX, Options{})
	if err != nil {
		t.Fatal(err)
	}
	doc := readZipPart(t, res.Bytes, "word/document.xml")
	styles := readZipPart(t, res.Bytes, "word/styles.xml")
	numbering := readZipPart(t, res.Bytes, "word/numbering.xml")
	rels := readZipPart(t, res.Bytes, "word/_rels/document.xml.rels")
	for _, want := range []string{
		`<w:pStyle w:val="Heading1"/>`,                       // real heading style
		`<w:numPr>`,                                          // real list, not literal "• "
		`<w:tblBorders>`, `<w:tblHeader/>`, `<w:cantSplit/>`, // table grid + repeating header + whole rows
		`<w:hyperlink r:id=`, `<w:strike/>`, // links and strikethrough
		`<w:pBdr>`, // horizontal rule
		`<w:pStyle w:val="Quote"/>`, `<w:pStyle w:val="CodeBlock"/>`,
	} {
		if !strings.Contains(doc, want) {
			t.Errorf("document.xml missing %q", want)
		}
	}
	if strings.Contains(doc, `<w:t xml:space="preserve">• `) {
		t.Error("bullet rendered as literal text instead of numbering")
	}
	for _, want := range []string{"<w:docDefaults>", `w:styleId="Heading1"`, `w:styleId="ListParagraph"`, `w:styleId="Hyperlink"`} {
		if !strings.Contains(styles, want) {
			t.Errorf("styles.xml missing %q", want)
		}
	}
	if !strings.Contains(numbering, `<w:numFmt w:val="bullet"/>`) || !strings.Contains(numbering, `<w:numFmt w:val="decimal"/>`) {
		t.Error("numbering.xml missing bullet or decimal list")
	}
	if !strings.Contains(rels, `TargetMode="External"`) || !strings.Contains(rels, "https://example.com") {
		t.Error("document rels missing the external hyperlink")
	}
}

func TestPPTXProfile(t *testing.T) {
	p := validPresentation()
	p.Slides[0].Blocks = append(p.Slides[0].Blocks,
		Block{Type: BlockParagraph, Text: "see [docs](https://example.com)"},
		Block{Type: BlockTable, Header: true, Table: [][]string{{"h1", "h2"}, {"c1", "c2"}}},
	)
	res, err := Generate(Input{Presentation: p}, FormatPPTX, Options{})
	if err != nil {
		t.Fatal(err)
	}
	slide := readZipPart(t, res.Bytes, "ppt/slides/slide1.xml")
	layout := readZipPart(t, res.Bytes, "ppt/slideLayouts/slideLayout1.xml")
	slideRels := readZipPart(t, res.Bytes, "ppt/slides/_rels/slide1.xml.rels")
	readZipPart(t, res.Bytes, "ppt/tableStyles.xml")
	for _, want := range []string{
		`<p:ph type="title"/>`,                                 // real title placeholder
		`<p:ph idx="1"/>`,                                      // body placeholder
		`<a:tbl>`, `<a:tblGrid>`, `<a:gridCol`, `firstRow="1"`, // real table object
		`<a:tcPr`, `hlinkClick`, // cell properties and a link
	} {
		if !strings.Contains(slide, want) {
			t.Errorf("slide1.xml missing %q", want)
		}
	}
	if !strings.Contains(layout, `<p:ph type="title"/>`) || !strings.Contains(layout, `<p:ph idx="1"/>`) {
		t.Error("slide layout missing title/body placeholders")
	}
	if !strings.Contains(slideRels, `TargetMode="External"`) {
		t.Error("slide rels missing the external hyperlink")
	}
}

func TestPDFProfile(t *testing.T) {
	res, err := Generate(narrativeIn(FormatMarkdown, richMD), FormatPDF, Options{Title: "Report"})
	if err != nil {
		t.Fatal(err)
	}
	text := roundTrip(t, res.Bytes, docconv.PDF)
	for _, want := range []string{"Page 1 of", "Report", "Report", "link", "todo", "done", "fmt.Println"} {
		if !strings.Contains(text, want) {
			t.Errorf("PDF text missing %q: %q", want, text)
		}
	}
	if strings.Contains(text, "**bold**") || strings.Contains(text, "~~gone~~") {
		t.Errorf("markers left in PDF text: %q", text)
	}
	// A link annotation and an outline bookmark are in the file.
	if !strings.Contains(string(res.Bytes), "/URI") {
		t.Error("PDF has no link annotation")
	}
	if !strings.Contains(string(res.Bytes), "/Outlines") {
		t.Error("PDF has no outline bookmarks for headings")
	}
}

func TestXLSXStyling(t *testing.T) {
	w := validWorkbook()
	w.Sheets[0].Rows = [][]Cell{{strCell("name"), strCell("qty")}, {strCell("a"), numCell(1)}}
	res, err := Generate(Input{Workbook: w}, FormatXLSX, Options{})
	if err != nil {
		t.Fatal(err)
	}
	styles := readZipPart(t, res.Bytes, "xl/styles.xml")
	sheet := readZipPart(t, res.Bytes, "xl/worksheets/sheet1.xml")
	if !strings.Contains(styles, "ECEFFF") {
		t.Error("styles.xml missing the theme header fill")
	}
	if !strings.Contains(sheet, `state="frozen"`) {
		t.Error("sheet missing the frozen header row")
	}
	if !strings.Contains(sheet, "customWidth") {
		t.Error("sheet missing content-based column widths")
	}
}

func TestThemeOption(t *testing.T) {
	// The plain preset renders the table header without a fill.
	res, err := Generate(narrativeIn(FormatMarkdown, "| a | b |\n| --- | --- |\n| 1 | 2 |\n"), FormatDOCX, Options{Theme: "plain"})
	if err != nil {
		t.Fatal(err)
	}
	if doc := readZipPart(t, res.Bytes, "word/document.xml"); strings.Contains(doc, `<w:shd`) {
		t.Error("plain theme must not fill the table header")
	}
	// An unknown theme is refused naming the choices.
	_, err = Generate(narrativeIn(FormatText, "hi"), FormatPDF, Options{Theme: "neon"})
	var fe *FieldError
	if !errors.As(err, &fe) || fe.Field != "theme" {
		t.Fatalf("err=%v, want FieldError on theme", err)
	}
	if !strings.Contains(err.Error(), "neon") {
		t.Fatalf("error should name the bad theme: %v", err)
	}
}

func TestCheckZipPackageGates(t *testing.T) {
	// A part that is not well-formed XML is refused.
	bad := zipPackageOrFatal(t, [][2]string{
		{"[Content_Types].xml", `<?xml version="1.0"?><Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"><Default Extension="xml" ContentType="application/xml"/></Types>`},
		{"a.xml", `<unclosed`},
	})
	if err := checkZipPackage(bad); err == nil {
		t.Error("malformed XML part accepted")
	}
	// A part with no content type is refused.
	noType := zipPackageOrFatal(t, [][2]string{
		{"[Content_Types].xml", `<?xml version="1.0"?><Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"><Default Extension="xml" ContentType="application/xml"/></Types>`},
		{"a.bin", "x"},
	})
	if err := checkZipPackage(noType); err == nil {
		t.Error("part without a content type accepted")
	}
	// A good package passes.
	res, err := Generate(narrativeIn(FormatMarkdown, richMD), FormatDOCX, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := checkZipPackage(res.Bytes); err != nil {
		t.Errorf("generated DOCX failed the package gate: %v", err)
	}
}

// zipPackageOrFatal builds a zip in tests.
func zipPackageOrFatal(t *testing.T, parts [][2]string) []byte {
	t.Helper()
	data, err := zipPackage(parts)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// TestLinkAllowlistAcrossFormats checks that a narrative with hostile link
// destinations produces generated files whose only hyperlink targets are
// http/https/mailto: PDF /URI annotations, DOCX relationships and PPTX
// relationships must not carry javascript:, data:, file: or tab-obfuscated
// destinations, and the result's warnings must name the dropped links.
func TestLinkAllowlistAcrossFormats(t *testing.T) {
	md := "see [good](https://good.example) and [bad](javascript:alert(1)) " +
		"[tab](<java\tscript:alert(1)>) [data](data:text/html,x) [file](file:///etc/passwd)\n"

	// DOCX: one external relationship, for the good link only.
	res, err := Generate(narrativeIn(FormatMarkdown, md), FormatDOCX, Options{})
	if err != nil {
		t.Fatal(err)
	}
	rels := readZipPart(t, res.Bytes, "word/_rels/document.xml.rels")
	for _, bad := range []string{"javascript", "data:", "file:"} {
		if strings.Contains(rels, bad) {
			t.Errorf("DOCX rels carry %q: %s", bad, rels)
		}
	}
	if !strings.Contains(rels, "https://good.example") {
		t.Error("DOCX rels missing the allowed link")
	}
	if doc := readZipPart(t, res.Bytes, "word/document.xml"); strings.Count(doc, "<w:hyperlink ") != 1 {
		t.Errorf("DOCX should have exactly one hyperlink, got:\n%s", doc)
	}
	if !hasLinkWarning(res.Warnings) {
		t.Errorf("DOCX warnings do not name the dropped links: %v", res.Warnings)
	}

	// PPTX: one hlinkClick relationship, for the good link only.
	res, err = Generate(narrativeIn(FormatMarkdown, md), FormatPPTX, Options{})
	if err != nil {
		t.Fatal(err)
	}
	slideRels := readZipPart(t, res.Bytes, "ppt/slides/_rels/slide1.xml.rels")
	for _, bad := range []string{"javascript", "data:", "file:"} {
		if strings.Contains(slideRels, bad) {
			t.Errorf("PPTX slide rels carry %q: %s", bad, slideRels)
		}
	}
	if !strings.Contains(slideRels, "https://good.example") {
		t.Error("PPTX slide rels missing the allowed link")
	}
	slide := readZipPart(t, res.Bytes, "ppt/slides/slide1.xml")
	if strings.Count(slide, "hlinkClick") != 1 {
		t.Errorf("PPTX slide should have exactly one link run:\n%s", slide)
	}
	if !hasLinkWarning(res.Warnings) {
		t.Errorf("PPTX warnings do not name the dropped links: %v", res.Warnings)
	}

	// PDF: one /URI annotation, for the good link only.
	res, err = Generate(narrativeIn(FormatMarkdown, md), FormatPDF, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(res.Bytes, []byte("/URI")) {
		t.Error("PDF has no link annotation for the allowed link")
	}
	if !bytes.Contains(res.Bytes, []byte("https://good.example")) {
		t.Error("PDF link annotation missing the allowed URL")
	}
	for _, bad := range []string{"javascript", "data:", "file:"} {
		if bytes.Contains(res.Bytes, []byte(bad)) {
			t.Errorf("PDF carries %q in a link annotation", bad)
		}
	}
	if !hasLinkWarning(res.Warnings) {
		t.Errorf("PDF warnings do not name the dropped links: %v", res.Warnings)
	}
}

// hasLinkWarning reports whether one warning names links rendered as plain
// text because their URL scheme is not allowed.
func hasLinkWarning(warnings []string) bool {
	for _, w := range warnings {
		if strings.Contains(w, "link") && strings.Contains(w, "plain text") {
			return true
		}
	}
	return false
}

// TestDeepListDOCXValidity checks that a very deeply nested Markdown list
// still produces a valid DOCX: every w:ilvl must reference a level the
// numbering part actually defines (0-2), so deep items flatten to the deepest
// defined level instead of an undefined w:ilvl="2999".
func TestDeepListDOCXValidity(t *testing.T) {
	md := strings.Repeat("- ", 3000) + "deep item\n"
	res, err := Generate(narrativeIn(FormatMarkdown, md), FormatDOCX, Options{})
	if err != nil {
		t.Fatal(err)
	}
	doc := readZipPart(t, res.Bytes, "word/document.xml")
	numbering := readZipPart(t, res.Bytes, "word/numbering.xml")
	defined := map[string]bool{}
	for _, m := range regexp.MustCompile(`<w:lvl w:ilvl="(\d+)"`).FindAllStringSubmatch(numbering, -1) {
		defined[m[1]] = true
	}
	if len(defined) == 0 {
		t.Fatal("numbering.xml defines no levels")
	}
	for _, m := range regexp.MustCompile(`<w:ilvl w:val="(\d+)"`).FindAllStringSubmatch(doc, -1) {
		if !defined[m[1]] {
			t.Errorf("document.xml uses w:ilvl=%s, which numbering.xml does not define", m[1])
		}
	}
	if !strings.Contains(doc, "deep item") {
		t.Error("the deep list item's text is missing from the DOCX")
	}
	// The generated package still passes the strict package gate.
	if err := checkZipPackage(res.Bytes); err != nil {
		t.Errorf("deep-list DOCX fails the package gate: %v", err)
	}
}

// TestDeepListPDF checks that a very deeply nested list still renders a PDF
// whose text layer carries the item (indents are capped with the list depth,
// so text cannot run off the page).
func TestDeepListPDF(t *testing.T) {
	md := strings.Repeat("- ", 3000) + "deep item\n"
	res, err := Generate(narrativeIn(FormatMarkdown, md), FormatPDF, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(res.Bytes, []byte("%PDF-")) {
		t.Fatal("not a PDF")
	}
	text := roundTrip(t, res.Bytes, docconv.PDF)
	if !strings.Contains(text, "deep item") {
		t.Fatalf("PDF text layer missing the deep item: %q", text)
	}
}

// TestTableZebraPhaseAligned checks that banded table rows use the same phase
// in every format: body rows with an even index (ri%2==0) get the zebra fill.
// In a header + two body rows table, exactly the third row (index 2) is
// banded in DOCX and PPTX alike.
func TestTableZebraPhaseAligned(t *testing.T) {
	p := validPresentation()
	p.Slides[0].Blocks = []Block{{Type: BlockTable, Header: true,
		Table: [][]string{{"h1", "h2"}, {"r1a", "r1b"}, {"r2a", "r2b"}}}}
	res, err := Generate(Input{Presentation: p}, FormatPPTX, Options{})
	if err != nil {
		t.Fatal(err)
	}
	slide := readZipPart(t, res.Bytes, "ppt/slides/slide1.xml")
	// One banded row of two cells: the fill appears once per cell.
	if n := strings.Count(slide, `val="F7F7F9"`); n != 2 {
		t.Errorf("PPTX zebra fill appears %d times, want 2 (one banded row, row index 2):\n%s", n, slide)
	}
	// The banded row is the last one: the fill sits after the third <a:tr>.
	fillAt := strings.Index(slide, `val="F7F7F9"`)
	rowPos := []int{}
	from := 0
	for i := 0; i < 3; i++ {
		idx := strings.Index(slide[from:], "<a:tr")
		if idx < 0 {
			break
		}
		rowPos = append(rowPos, from+idx)
		from += idx + 1
	}
	if len(rowPos) != 3 || fillAt < rowPos[2] {
		t.Errorf("PPTX zebra fill is not in the third row (row starts %v, fill at %d)", rowPos, fillAt)
	}

	// DOCX bands the same row.
	md := "| h1 | h2 |\n| --- | --- |\n| r1a | r1b |\n| r2a | r2b |\n"
	res, err = Generate(narrativeIn(FormatMarkdown, md), FormatDOCX, Options{})
	if err != nil {
		t.Fatal(err)
	}
	doc := readZipPart(t, res.Bytes, "word/document.xml")
	if n := strings.Count(doc, `w:fill="F7F7F9"`); n != 2 {
		t.Errorf("DOCX zebra fill appears %d times, want 2 (one banded row, row index 2):\n%s", n, doc)
	}
	// The plain preset has no zebra at all, in either format.
	res, err = Generate(Input{Presentation: p}, FormatPPTX, Options{Theme: "plain"})
	if err != nil {
		t.Fatal(err)
	}
	if slide := readZipPart(t, res.Bytes, "ppt/slides/slide1.xml"); strings.Contains(slide, "F7F7F9") {
		t.Error("plain theme must not band rows in PPTX")
	}
}
