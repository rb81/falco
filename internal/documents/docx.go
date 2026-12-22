// This file writes DOCX output with a bounded fixed-profile writer on
// archive/zip and encoding/xml — no dependency. The package always carries a
// styles part (document defaults plus Heading, List, Quote, Code and Hyperlink
// styles), a numbering part for real bullet and numbered lists, and tables
// with explicit borders, a repeating header row and whole rows, so the file
// looks the same in Word and LibreOffice and works with the navigation pane,
// TOCs and screen readers. A narrative input projects its Markdown blocks
// into this profile; the model never writes OOXML.
package documents

import (
	"fmt"
	"strings"
)

// linkSet collects the external hyperlink targets of one generated file and
// hands out relationship IDs for them (shared by the DOCX and PPTX writers).
type linkSet struct {
	urls  []string
	byURL map[string]string
}

func newLinkSet() *linkSet {
	return &linkSet{byURL: map[string]string{}}
}

// relID returns the relationship ID for a URL, adding it when new. Styles and
// numbering use rId1 and rId2, so hyperlinks start at rId10.
func (l *linkSet) relID(url string) string {
	if id, ok := l.byURL[url]; ok {
		return id
	}
	id := fmt.Sprintf("rId%d", 10+len(l.urls))
	l.urls = append(l.urls, url)
	l.byURL[url] = id
	return id
}

// docxMaxListLevel is the deepest list level the numbering part defines
// (levels 0-2). List items nested deeper (the parser caps list depth at
// maxListDepth) flatten to this level, so every emitted w:ilvl references a
// defined level and the file stays valid.
const docxMaxListLevel = 2

// docxIlvl clamps a parsed list depth to the levels the numbering part defines.
func docxIlvl(depth int) int {
	if depth > docxMaxListLevel {
		return docxMaxListLevel
	}
	return depth
}

// narrativeToDOCX projects narrative content to a DOCX in the fixed profile.
// Markdown structure maps to heading styles, paragraphs, real lists, tables,
// quotes, code blocks and rules; inline bold, italic, code, strikethrough and
// links render as styled runs (links are real hyperlinks). Plain text becomes
// paragraphs. The projection is lossy about layout, which the warning names.
func narrativeToDOCX(n *Narrative, th Theme) (Result, error) {
	var blocks []mdBlock
	var parseWarnings []string
	if n.Format == FormatMarkdown {
		blocks, parseWarnings = parseMarkdown(n.Content)
	} else {
		blocks = textBlocks(n.Content)
	}
	data, err := writeDOCX(blocks, th)
	if err != nil {
		return Result{}, err
	}
	warnings := []string{"fixed-profile DOCX: the theme's styles, real lists, bordered tables and hyperlinks render; images and raw HTML do not, and layout beyond the profile (columns, text boxes) is not preserved"}
	warnings = append(warnings, parseWarnings...)
	if n.Format == FormatMarkdown {
		warnings = append(warnings, "Markdown outside the recognized blocks is kept as literal text")
	}
	return Result{Format: FormatDOCX, Fidelity: FidelityProjected, Rule: "fixed-profile-blocks", Warnings: warnings, Bytes: data}, nil
}

// docxHalfPt converts a theme point size to OOXML half-points.
func docxHalfPt(pt float64) int {
	return int(pt*2 + 0.5)
}

// docxTwips converts points to twips (1 pt = 20 twips).
func docxTwips(pt float64) int {
	return int(pt*20 + 0.5)
}

// docxRuns builds the run elements for inline spans. size is the font size in
// half-points, 0 for the document default. Links become w:hyperlink elements
// referencing collected relationships, with the Hyperlink character style.
func docxRuns(spans []span, links *linkSet, size int, mono string) string {
	var b strings.Builder
	for _, s := range spans {
		if s.text == "" {
			continue
		}
		var props strings.Builder
		if s.link != "" {
			props.WriteString(`<w:rStyle w:val="Hyperlink"/>`)
		}
		if s.bold {
			props.WriteString("<w:b/>")
		}
		if s.italic {
			props.WriteString("<w:i/>")
		}
		if s.strike {
			props.WriteString("<w:strike/>")
		}
		if s.code {
			fmt.Fprintf(&props, `<w:rFonts w:ascii="%s" w:hAnsi="%s"/>`, mono, mono)
		}
		if size > 0 {
			fmt.Fprintf(&props, `<w:sz w:val="%d"/>`, size)
		}
		rpr := ""
		if props.Len() > 0 {
			rpr = "<w:rPr>" + props.String() + "</w:rPr>"
		}
		// A literal newline in the text becomes a line break element.
		parts := strings.Split(s.text, "\n")
		var text strings.Builder
		for i, p := range parts {
			if i > 0 {
				text.WriteString("<w:br/>")
			}
			fmt.Fprintf(&text, `<w:t xml:space="preserve">%s</w:t>`, xmlEscape(p))
		}
		run := fmt.Sprintf(`<w:r>%s%s</w:r>`, rpr, text.String())
		if s.link != "" {
			fmt.Fprintf(&b, `<w:hyperlink r:id="%s" w:history="1">%s</w:hyperlink>`, links.relID(s.link), run)
		} else {
			b.WriteString(run)
		}
	}
	return b.String()
}

// writeDOCX builds a minimal DOCX package from parsed blocks, in the theme.
func writeDOCX(blocks []mdBlock, th Theme) ([]byte, error) {
	links := newLinkSet()
	var body strings.Builder
	body.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` + "\n")
	body.WriteString(`<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><w:body>`)
	var emit func(b mdBlock)
	emit = func(b mdBlock) {
		switch b.kind {
		case "heading":
			style := "Heading3"
			switch {
			case b.level == 1:
				style = "Heading1"
			case b.level == 2:
				style = "Heading2"
			}
			fmt.Fprintf(&body, `<w:p><w:pPr><w:pStyle w:val="%s"/></w:pPr>%s</w:p>`, style, docxRuns(b.spans, links, 0, th.Mono))
		case "para":
			fmt.Fprintf(&body, `<w:p>%s</w:p>`, docxRuns(b.spans, links, 0, th.Mono))
		case "list":
			for _, line := range listFlat(b.list) {
				numID := 1
				if line.ordered {
					numID = 2
				}
				fmt.Fprintf(&body, `<w:p><w:pPr><w:pStyle w:val="ListParagraph"/><w:numPr><w:ilvl w:val="%d"/><w:numId w:val="%d"/></w:numPr></w:pPr>%s</w:p>`,
					docxIlvl(line.depth), numID, docxRuns(line.spans, links, 0, th.Mono))
			}
		case "table":
			writeDOCXTable(&body, b.table, links, th)
		case "quote":
			for _, child := range b.blocks {
				switch child.kind {
				case "para", "heading":
					fmt.Fprintf(&body, `<w:p><w:pPr><w:pStyle w:val="Quote"/></w:pPr>%s</w:p>`, docxRuns(child.spans, links, 0, th.Mono))
				case "list":
					for _, line := range listFlat(child.list) {
						numID := 1
						if line.ordered {
							numID = 2
						}
						fmt.Fprintf(&body, `<w:p><w:pPr><w:pStyle w:val="Quote"/><w:numPr><w:ilvl w:val="%d"/><w:numId w:val="%d"/></w:numPr></w:pPr>%s</w:p>`, docxIlvl(line.depth), numID, docxRuns(line.spans, links, 0, th.Mono))
					}
				default:
					emit(child)
				}
			}
		case "code":
			for _, line := range strings.Split(spanText(b.spans), "\n") {
				fmt.Fprintf(&body, `<w:p><w:pPr><w:pStyle w:val="CodeBlock"/></w:pPr><w:r><w:rPr><w:rFonts w:ascii="%s" w:hAnsi="%s"/></w:rPr><w:t xml:space="preserve">%s</w:t></w:r></w:p>`, th.Mono, th.Mono, xmlEscape(line))
			}
		case "hr":
			fmt.Fprintf(&body, `<w:p><w:pPr><w:pBdr><w:bottom w:val="single" w:sz="4" w:space="1" w:color="%s"/></w:pBdr></w:pPr></w:p>`, th.Border)
		}
	}
	for _, b := range blocks {
		emit(b)
	}
	body.WriteString(`<w:sectPr><w:pgSz w:w="11906" w:h="16838"/><w:pgMar w:top="1440" w:right="1440" w:bottom="1440" w:left="1440" w:header="708" w:footer="708" w:gutter="0"/></w:sectPr></w:body></w:document>`)
	return zipPackage([][2]string{
		{"[Content_Types].xml", docxContentTypes},
		{"_rels/.rels", docxRels},
		{"word/document.xml", body.String()},
		{"word/_rels/document.xml.rels", docxDocRels(links)},
		{"word/styles.xml", docxStyles(th)},
		{"word/numbering.xml", docxNumbering},
	})
}

// writeDOCXTable writes one table: explicit borders, cell margins, weighted
// column widths, a repeating header row (when header is set) and whole rows.
func writeDOCXTable(body *strings.Builder, t *mdTable, links *linkSet, th Theme) {
	rows := t.rows
	cols := tableCols(rows)
	if cols == 0 {
		return
	}
	contentTwips := 11906 - 2*1440
	widths := docxColumnWidths(rows, cols, contentTwips)
	body.WriteString("<w:tbl><w:tblPr>")
	fmt.Fprintf(body, `<w:tblW w:w="%d" w:type="dxa"/>`, contentTwips)
	fmt.Fprintf(body, `<w:tblBorders><w:top w:val="single" w:sz="4" w:space="0" w:color="%s"/><w:left w:val="single" w:sz="4" w:space="0" w:color="%s"/><w:bottom w:val="single" w:sz="4" w:space="0" w:color="%s"/><w:right w:val="single" w:sz="4" w:space="0" w:color="%s"/><w:insideH w:val="single" w:sz="4" w:space="0" w:color="%s"/><w:insideV w:val="single" w:sz="4" w:space="0" w:color="%s"/></w:tblBorders>`,
		th.Border, th.Border, th.Border, th.Border, th.Border, th.Border)
	body.WriteString(`<w:tblCellMar><w:top w:w="40" w:type="dxa"/><w:left w:w="108" w:type="dxa"/><w:bottom w:w="40" w:type="dxa"/><w:right w:w="108" w:type="dxa"/></w:tblCellMar>`)
	body.WriteString("</w:tblPr><w:tblGrid>")
	for ci := 0; ci < cols; ci++ {
		fmt.Fprintf(body, `<w:gridCol w:w="%d"/>`, widths[ci])
	}
	body.WriteString("</w:tblGrid>")
	for ri, row := range rows {
		header := t.header && ri == 0
		body.WriteString("<w:tr><w:trPr>")
		if header {
			body.WriteString("<w:tblHeader/>")
		}
		body.WriteString("<w:cantSplit/>")
		body.WriteString("</w:trPr>")
		for ci := 0; ci < cols; ci++ {
			cell := ""
			if ci < len(row) {
				cell = row[ci]
			}
			body.WriteString("<w:tc><w:tcPr>")
			fmt.Fprintf(body, `<w:tcW w:w="%d" w:type="dxa"/>`, widths[ci])
			if header && th.TableHeaderFill && th.AccentSoft != "" {
				fmt.Fprintf(body, `<w:shd w:val="clear" w:color="auto" w:fill="%s"/>`, th.AccentSoft)
			} else if !header && th.Zebra != "" && ri%2 == 0 {
				fmt.Fprintf(body, `<w:shd w:val="clear" w:color="auto" w:fill="%s"/>`, th.Zebra)
			}
			body.WriteString("</w:tcPr>")
			align := ""
			if ci < len(t.aligns) {
				switch t.aligns[ci] {
				case "c":
					align = `<w:jc w:val="center"/>`
				case "r":
					align = `<w:jc w:val="right"/>`
				}
			}
			spans := parseInline(cell)
			if header {
				for i := range spans {
					spans[i].bold = true
				}
			}
			fmt.Fprintf(body, `<w:p><w:pPr>%s</w:pPr>%s</w:p>`, align, docxRuns(spans, links, 0, th.Mono))
			body.WriteString("</w:tc>")
		}
		body.WriteString("</w:tr>")
	}
	body.WriteString("</w:tbl>")
}

// docxColumnWidths weights columns by their widest cell, in twips.
func docxColumnWidths(rows [][]string, cols, total int) []int {
	weights := make([]int, cols)
	for ci := range weights {
		weights[ci] = 900
	}
	for _, row := range rows {
		for ci := 0; ci < cols && ci < len(row); ci++ {
			// Rough width: 100 twips per character at body size.
			if w := len([]rune(row[ci]))*100 + 216; w > weights[ci] {
				weights[ci] = w
			}
		}
	}
	totalW := 0
	for _, w := range weights {
		totalW += w
	}
	out := make([]int, cols)
	for ci := range out {
		out[ci] = weights[ci] * total / totalW
	}
	return out
}

// docxContentTypes is the package content-types part with styles+numbering.
const docxContentTypes = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"><Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/><Default Extension="xml" ContentType="application/xml"/><Override PartName="/word/document.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.document.main+xml"/><Override PartName="/word/styles.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.styles+xml"/><Override PartName="/word/numbering.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.numbering+xml"/></Types>`

const docxRels = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="word/document.xml"/></Relationships>`

// docxDocRels builds word/_rels/document.xml.rels: styles, numbering, then one
// external relationship per collected hyperlink.
func docxDocRels(links *linkSet) string {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` + "\n")
	b.WriteString(`<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">`)
	b.WriteString(`<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/styles" Target="styles.xml"/>`)
	b.WriteString(`<Relationship Id="rId2" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/numbering" Target="numbering.xml"/>`)
	for i, u := range links.urls {
		fmt.Fprintf(&b, `<Relationship Id="rId%d" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/hyperlink" Target="%s" TargetMode="External"/>`, 10+i, xmlEscape(u))
	}
	b.WriteString(`</Relationships>`)
	return b.String()
}

// docxStyles builds word/styles.xml from the theme: document defaults, Normal,
// three heading styles with outline levels and keep-with-next, list, quote,
// code and hyperlink styles.
func docxStyles(th Theme) string {
	half := func(pt float64) int { return docxHalfPt(pt) }
	sp := func(pt, factor float64) int { return docxTwips(pt * factor) }
	return `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` + "\n" +
		`<w:styles xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main">` +
		`<w:docDefaults><w:rPrDefault><w:rPr>` +
		fmt.Sprintf(`<w:rFonts w:ascii="%s" w:hAnsi="%s" w:cs="%s"/><w:sz w:val="%d"/><w:szCs w:val="%d"/><w:lang w:val="en-US"/>`, th.Sans, th.Sans, th.Sans, half(th.Body), half(th.Body)) +
		`</w:rPr></w:rPrDefault><w:pPrDefault><w:pPr>` +
		fmt.Sprintf(`<w:spacing w:after="%d" w:line="%d" w:lineRule="auto"/>`, sp(th.Body, th.ParaAfterFactor), int(240*th.LineFactor)) +
		`</w:pPr></w:pPrDefault></w:docDefaults>` +
		fmt.Sprintf(`<w:style w:type="paragraph" w:default="1" w:styleId="Normal"><w:name w:val="Normal"/><w:rPr><w:rFonts w:ascii="%s" w:hAnsi="%s"/><w:sz w:val="%d"/></w:rPr></w:style>`, th.Sans, th.Sans, half(th.Body)) +
		docxHeadingStyle("Heading1", "Heading 1", th.H1, 0, th, sp) +
		docxHeadingStyle("Heading2", "Heading 2", th.H2, 1, th, sp) +
		docxHeadingStyle("Heading3", "Heading 3", th.H3, 2, th, sp) +
		`<w:style w:type="paragraph" w:styleId="ListParagraph"><w:name w:val="List Paragraph"/><w:basedOn w:val="Normal"/><w:pPr><w:ind w:left="720" w:hanging="360"/></w:pPr></w:style>` +
		fmt.Sprintf(`<w:style w:type="paragraph" w:styleId="Quote"><w:name w:val="Quote"/><w:basedOn w:val="Normal"/><w:pPr><w:ind w:left="720"/></w:pPr><w:rPr><w:color w:val="%s"/></w:rPr></w:style>`, th.Muted) +
		fmt.Sprintf(`<w:style w:type="paragraph" w:styleId="CodeBlock"><w:name w:val="Code Block"/><w:basedOn w:val="Normal"/><w:pPr><w:ind w:left="360"/>%s</w:pPr><w:rPr><w:rFonts w:ascii="%s" w:hAnsi="%s"/><w:sz w:val="%d"/></w:rPr></w:style>`, docxShading(th), th.Mono, th.Mono, half(th.Small)) +
		fmt.Sprintf(`<w:style w:type="character" w:styleId="Hyperlink"><w:name w:val="Hyperlink"/><w:rPr><w:color w:val="%s"/><w:u w:val="single"/></w:rPr></w:style>`, th.Accent) +
		`</w:styles>`
}

// docxShading returns a paragraph shading element for the zebra fill, or "".
func docxShading(th Theme) string {
	if th.Zebra == "" {
		return ""
	}
	return fmt.Sprintf(`<w:shd w:val="clear" w:color="auto" w:fill="%s"/>`, th.Zebra)
}

// docxHeadingStyle builds one heading style: bold, sized, ink-coloured, with
// outline level, keep-with-next and the theme's heading spacing.
func docxHeadingStyle(id, name string, pt float64, lvl int, th Theme, sp func(pt, factor float64) int) string {
	return fmt.Sprintf(`<w:style w:type="paragraph" w:styleId="%s"><w:name w:val="%s"/><w:basedOn w:val="Normal"/><w:next w:val="Normal"/><w:pPr><w:keepNext/><w:spacing w:before="%d" w:after="%d"/><w:outlineLvl w:val="%d"/></w:pPr><w:rPr><w:rFonts w:ascii="%s" w:hAnsi="%s"/><w:b/><w:color w:val="%s"/><w:sz w:val="%d"/></w:rPr></w:style>`,
		id, name, sp(pt, th.HeadBeforeFactor), sp(pt, th.HeadAfterFactor), lvl, th.Sans, th.Sans, th.Ink, docxHalfPt(pt))
}

// docxNumbering is the numbering part: one bullet and one decimal abstract
// list, three levels each, mapped to numId 1 and 2.
var docxNumbering = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<w:numbering xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:abstractNum w:abstractNumId="0"><w:multiLevelType w:val="multilevel"/>` +
	docxNumLevel(0, "bullet", "•", 720) + docxNumLevel(1, "bullet", "◦", 1440) + docxNumLevel(2, "bullet", "▪", 2160) +
	`</w:abstractNum><w:abstractNum w:abstractNumId="1"><w:multiLevelType w:val="multilevel"/>` +
	docxNumLevel(0, "decimal", "%1.", 720) + docxNumLevel(1, "decimal", "%2.", 1440) + docxNumLevel(2, "decimal", "%3.", 2160) +
	`</w:abstractNum><w:num w:numId="1"><w:abstractNumId w:val="0"/></w:num><w:num w:numId="2"><w:abstractNumId w:val="1"/></w:num></w:numbering>`

// docxNumLevel builds one numbering level element.
func docxNumLevel(ilvl int, format, text string, indent int) string {
	return fmt.Sprintf(`<w:lvl w:ilvl="%d"><w:start w:val="1"/><w:numFmt w:val="%s"/><w:lvlText w:val="%s"/><w:lvlJc w:val="left"/><w:pPr><w:ind w:left="%d" w:hanging="360"/></w:pPr></w:lvl>`, ilvl, format, text, indent)
}
