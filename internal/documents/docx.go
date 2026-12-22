// This file writes DOCX output with a bounded fixed-profile writer on
// archive/zip and encoding/xml — no dependency. The profile is headings
// (rendered bold and larger, without a styles part), paragraphs, bullet lists
// (as "• " paragraphs) and simple tables. A narrative input projects its
// Markdown blocks into this profile; the model never writes OOXML.
package documents

import (
	"fmt"
	"strings"
)

// DOCX package parts, fixed by the writer.
const (
	docxContentTypes = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"><Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/><Default Extension="xml" ContentType="application/xml"/><Override PartName="/word/document.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.document.main+xml"/></Types>`
	docxRels = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="word/document.xml"/></Relationships>`
)

// narrativeToDOCX projects narrative content to a DOCX in the fixed profile.
// Markdown structure maps to headings, paragraphs, bullets and tables, and
// inline bold, italic and code render as styled runs; plain text becomes
// paragraphs. The projection is lossy about styling, which the warning names.
func narrativeToDOCX(n *Narrative) (Result, error) {
	var blocks []mdBlock
	if n.Format == FormatMarkdown {
		blocks = parseMarkdownBlocks(n.Content)
	} else {
		blocks = textBlocks(n.Content)
	}
	data, err := writeDOCX(blocks)
	if err != nil {
		return Result{}, err
	}
	warnings := []string{"fixed-profile DOCX: headings are bold and larger, bullets are • paragraphs; inline bold, italic and code render, but links, images and other styling are not preserved"}
	if n.Format == FormatMarkdown {
		warnings = append(warnings, "Markdown markers outside recognized blocks or spans are kept as literal text")
	}
	return Result{Format: FormatDOCX, Fidelity: FidelityProjected, Rule: "fixed-profile-blocks", Warnings: warnings, Bytes: data}, nil
}

// docxRuns builds the run elements for inline spans. baseBold applies bold to
// every run (headings); size is the font size in half-points, 0 for the
// document default. Code spans use a monospace font name the viewer
// substitutes if absent.
func docxRuns(spans []span, baseBold bool, size int) string {
	var b strings.Builder
	for _, s := range spans {
		if s.text == "" {
			continue
		}
		var props strings.Builder
		if s.bold || baseBold {
			props.WriteString("<w:b/>")
		}
		if s.italic {
			props.WriteString("<w:i/>")
		}
		if s.code {
			props.WriteString(`<w:rFonts w:ascii="Consolas" w:hAnsi="Consolas"/>`)
		}
		if size > 0 {
			fmt.Fprintf(&props, `<w:sz w:val="%d"/>`, size)
		}
		rpr := ""
		if props.Len() > 0 {
			rpr = "<w:rPr>" + props.String() + "</w:rPr>"
		}
		fmt.Fprintf(&b, `<w:r>%s<w:t xml:space="preserve">%s</w:t></w:r>`, rpr, xmlEscape(s.text))
	}
	return b.String()
}

// writeDOCX builds a minimal DOCX package from parsed blocks.
func writeDOCX(blocks []mdBlock) ([]byte, error) {
	var body strings.Builder
	body.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` + "\n")
	body.WriteString(`<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:body>`)
	for _, block := range blocks {
		switch block.kind {
		case "h1", "h2", "h3":
			size := map[string]int{"h1": 32, "h2": 28, "h3": 24}[block.kind]
			fmt.Fprintf(&body, `<w:p>%s</w:p>`, docxRuns(parseInline(block.text), true, size))
		case "para":
			fmt.Fprintf(&body, `<w:p>%s</w:p>`, docxRuns(parseInline(block.text), false, 0))
		case "bullets":
			for _, bullet := range block.bullets {
				fmt.Fprintf(&body, `<w:p>%s%s</w:p>`, docxRuns(plainSpan("• "), false, 0), docxRuns(parseInline(bullet), false, 0))
			}
		case "table":
			body.WriteString("<w:tbl>")
			for _, row := range block.table {
				body.WriteString("<w:tr>")
				for _, cell := range row {
					fmt.Fprintf(&body, `<w:tc><w:p>%s</w:p></w:tc>`, docxRuns(parseInline(cell), false, 0))
				}
				body.WriteString("</w:tr>")
			}
			body.WriteString("</w:tbl>")
		}
	}
	body.WriteString(`<w:sectPr><w:pgSz w:w="11906" w:h="16838"/></w:sectPr></w:body></w:document>`)
	return zipPackage([][2]string{
		{"[Content_Types].xml", docxContentTypes},
		{"_rels/.rels", docxRels},
		{"word/document.xml", body.String()},
	})
}
