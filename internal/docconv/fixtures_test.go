// This file builds small valid files in memory for the converter tests, one
// builder per format, so no binary fixtures are stored in the repository.
package docconv

import (
	"archive/zip"
	"bytes"
	"fmt"
	"strings"
)

// part is one named entry of a test archive.
type part struct{ name, body string }

// makeZip builds a ZIP archive from parts, in order.
func makeZip(parts ...part) []byte {
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for _, p := range parts {
		f, _ := w.Create(p.name)
		f.Write([]byte(p.body))
	}
	w.Close()
	return buf.Bytes()
}

// makePDF builds a one-page PDF whose page shows text (empty text gives a
// page with no text layer). encrypted adds a standard-security /Encrypt entry
// that an empty password does not open.
func makePDF(text string, encrypted bool) []byte {
	var b bytes.Buffer
	var offsets []int
	obj := func(body string) {
		offsets = append(offsets, b.Len())
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", len(offsets), body)
	}
	b.WriteString("%PDF-1.4\n")
	obj("<< /Type /Catalog /Pages 2 0 R >>")
	obj("<< /Type /Pages /Kids [3 0 R] /Count 1 >>")
	obj("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 200 200] /Contents 4 0 R /Resources << /Font << /F1 5 0 R >> >> >>")
	stream := ""
	if text != "" {
		stream = "BT /F1 12 Tf 20 100 Td (" + text + ") Tj ET"
	}
	obj(fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(stream), stream))
	obj("<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>")
	extra := ""
	if encrypted {
		pad := "<" + strings.Repeat("ab", 32) + ">"
		extra = " /ID [<00112233445566778899aabbccddeeff> <00112233445566778899aabbccddeeff>] /Encrypt << /Filter /Standard /V 1 /R 2 /O " + pad + " /U " + pad + " /P -4 >>"
	}
	xref := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", len(offsets)+1)
	for _, o := range offsets {
		fmt.Fprintf(&b, "%010d 00000 n \n", o)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R%s >>\nstartxref\n%d\n%%%%EOF\n", len(offsets)+1, extra, xref)
	return b.Bytes()
}

const wNS = `xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"`

// makeDocx builds a Word file with a heading, a paragraph and a 2x2 table.
func makeDocx() []byte {
	body := `<?xml version="1.0" encoding="UTF-8"?><w:document ` + wNS + `><w:body>` +
		`<w:p><w:pPr><w:pStyle w:val="Heading1"/></w:pPr><w:r><w:t>Plan</w:t></w:r></w:p>` +
		`<w:p><w:r><w:t>Falcons</w:t></w:r><w:r><w:tab/><w:t>fly &amp; hunt</w:t></w:r></w:p>` +
		`<w:tbl><w:tr><w:tc><w:p><w:r><w:t>a1</w:t></w:r></w:p></w:tc><w:tc><w:p><w:r><w:t>b1</w:t></w:r></w:p></w:tc></w:tr>` +
		`<w:tr><w:tc><w:p><w:r><w:t>a2</w:t></w:r></w:p></w:tc><w:tc><w:p><w:r><w:t>b2</w:t></w:r></w:p></w:tc></w:tr></w:tbl>` +
		`</w:body></w:document>`
	return makeZip(part{"[Content_Types].xml", `<Types/>`}, part{"word/document.xml", body})
}

const (
	sNS = `xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"`
	rNS = `xmlns="http://schemas.openxmlformats.org/package/2006/relationships"`
)

// makeXlsx builds a workbook with two sheets (the second listed file first in
// the archive): shared strings, an inline string, a boolean and a number.
func makeXlsx(sheet1 string) []byte {
	if sheet1 == "" {
		sheet1 = `<sheetData><row r="1"><c r="A1" t="s"><v>0</v></c><c r="B1"><v>42</v></c></row>` +
			`<row r="2"><c r="A2" t="inlineStr"><is><t>inline</t></is></c><c r="B2" t="b"><v>1</v></c></row>` +
			`<row r="3"><c r="A3"/></row></sheetData>`
	}
	return makeZip(
		part{"xl/worksheets/sheet2.xml", `<worksheet ` + sNS + `><sheetData><row><c t="s"><v>1</v></c></row></sheetData></worksheet>`},
		part{"xl/workbook.xml", `<workbook ` + sNS + `><sheets><sheet name="Budget" sheetId="1" r:id="rId1"/><sheet name="Notes" sheetId="2" r:id="rId2"/></sheets></workbook>`},
		part{"xl/_rels/workbook.xml.rels", `<Relationships ` + rNS + `><Relationship Id="rId1" Target="worksheets/sheet1.xml"/><Relationship Id="rId2" Target="worksheets/sheet2.xml"/></Relationships>`},
		part{"xl/sharedStrings.xml", `<sst ` + sNS + `><si><t>total</t></si><si><r><t>second</t></r><r><t> sheet</t></r><rPh><t>IGNORED</t></rPh></si></sst>`},
		part{"xl/worksheets/sheet1.xml", `<worksheet ` + sNS + `>` + sheet1 + `</worksheet>`},
	)
}

const pNS = `xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main" xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"`

// makePptx builds a deck whose presentation order is the reverse of the file
// numbering, to show that order comes from the presentation.
func makePptx() []byte {
	slide := func(text string) string {
		return `<p:sld ` + pNS + `><p:cSld><p:spTree><p:sp><p:txBody><a:p><a:r><a:t>` + text + `</a:t></a:r></a:p></p:txBody></p:sp></p:spTree></p:cSld></p:sld>`
	}
	return makeZip(
		part{"ppt/presentation.xml", `<p:presentation ` + pNS + `><p:sldIdLst><p:sldId id="256" r:id="rId2"/><p:sldId id="257" r:id="rId1"/></p:sldIdLst></p:presentation>`},
		part{"ppt/_rels/presentation.xml.rels", `<Relationships ` + rNS + `><Relationship Id="rId1" Target="slides/slide1.xml"/><Relationship Id="rId2" Target="slides/slide2.xml"/></Relationships>`},
		part{"ppt/slides/slide1.xml", slide("second slide")},
		part{"ppt/slides/slide2.xml", slide("first slide")},
	)
}

const oNS = `xmlns:office="urn:oasis:names:tc:opendocument:xmlns:office:1.0" xmlns:text="urn:oasis:names:tc:opendocument:xmlns:text:1.0" xmlns:table="urn:oasis:names:tc:opendocument:xmlns:table:1.0" xmlns:draw="urn:oasis:names:tc:opendocument:xmlns:drawing:1.0"`

// makeODF builds an OpenDocument file of the given format with sample content.
func makeODF(f Format) []byte {
	mime := map[Format]string{ODT: "text", ODS: "spreadsheet", ODP: "presentation"}[f]
	var content string
	switch f {
	case ODT:
		content = `<text:h text:outline-level="2">Intro</text:h><text:p>Hello<text:s/>there<text:tab/>friend</text:p>` +
			`<table:table><table:table-row><table:table-cell><text:p>x</text:p></table:table-cell><table:table-cell><text:p>y</text:p></table:table-cell></table:table-row></table:table>`
	case ODS:
		content = `<table:table table:name="Data"><table:table-row><table:table-cell><text:p>cat</text:p></table:table-cell>` +
			`<table:table-cell table:number-columns-repeated="1000000"/></table:table-row>` +
			`<table:table-row table:number-rows-repeated="1000000"><table:table-cell/></table:table-row>` +
			`<table:table-row><table:table-cell><text:p>dog</text:p></table:table-cell></table:table-row></table:table>`
	case ODP:
		content = `<draw:page><text:p>one</text:p></draw:page><draw:page><text:p>two</text:p></draw:page>`
	}
	return makeZip(
		part{"mimetype", "application/vnd.oasis.opendocument." + mime},
		part{"content.xml", `<office:document-content ` + oNS + `><office:body>` + content + `</office:body></office:document-content>`},
	)
}
