// Golden structural tests for the document profile: every binary format must
// carry the parts and markup that make it look right and open cleanly in real
// applications — DOCX styles/numbering/table properties/hyperlinks, PPTX
// placeholders and real table objects, PDF footer and outline, XLSX styling —
// plus the package-level gates (well-formed parts, content types).
package documents

import (
	"errors"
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
		`<w:pStyle w:val="Heading1"/>`,            // real heading style
		`<w:numPr>`,                                // real list, not literal "• "
		`<w:tblBorders>`, `<w:tblHeader/>`, `<w:cantSplit/>`, // table grid + repeating header + whole rows
		`<w:hyperlink r:id=`, `<w:strike/>`,        // links and strikethrough
		`<w:pBdr>`,                                 // horizontal rule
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
		`<p:ph type="title"/>`, // real title placeholder
		`<p:ph idx="1"/>`,      // body placeholder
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
