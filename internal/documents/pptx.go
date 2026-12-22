// This file writes PPTX output with a bounded fixed-profile writer on
// archive/zip and encoding/xml — no dependency (pptx-go was reviewed and
// rejected for adoption). The profile is 16:9 slides that use the layout's
// real title and body placeholders (so Outline view and screen readers work),
// with stacked text shapes for content, real a:tbl table objects (up to 10
// columns; wider tables fall back to aligned text lines), real list bullets
// and auto numbers, and hyperlinks. Inline bold, italic, code and
// strikethrough render as styled runs in the theme's colours and fonts.
// A presentation input is its native format; a narrative projects one slide
// per heading section. Content that does not fit a slide is refused, never
// shrunk or cut. Real-application opening checks remain an owner-run gate.
package documents

import (
	"fmt"
	"strings"
)

// pptTableStyleID is the GUID of the table style defined in
// ppt/tableStyles.xml (our own, so the look follows the theme; cell fills and
// borders are set explicitly on top of it).
const pptTableStyleID = "{8B7A2C1D-3F4E-4A5B-9C6D-1E2F3A4B5C6D}"

// Slide geometry in EMU (914400 per inch), 16:9.
const (
	pptSlideCX      = 12192000
	pptSlideCY      = 6858000
	pptMarginX      = 457200   // 0.5 in
	pptTextCX       = 11277600 // 12.33 in
	pptTitleY       = 274638   // 0.3 in
	pptTitleCY      = 822960   // 0.9 in
	pptBodyY        = 1371600  // 1.5 in
	pptFitBottom    = 6400800  // 7.0 in: content must end above this
	pptMaxTableCols = 10       // wider tables render as aligned text lines
	pptTableMarH    = 91440    // cell horizontal margin, EMU
	pptTableMarV    = 45720    // cell vertical margin, EMU
	pptTableMinCol  = 685800   // 0.75 in minimum column width
)

// pptCharsPerLine estimates the characters that fit one line at a font size
// (hundredths of a point), assuming an average glyph advance of half the size.
func pptCharsPerLine(size int) int {
	cpl := int(float64(pptTextCX) / (0.5 * float64(size) / 100 * 12700))
	if cpl < 10 {
		cpl = 10
	}
	return cpl
}

// pptLineCY returns the line height in EMU for a font size (1.2 spacing).
func pptLineCY(size int) int {
	return int(float64(size)/100*12700*1.2 + 0.5)
}

// pptTextWidthEMU estimates the width of text at a font size in EMU.
func pptTextWidthEMU(text string, size int) int {
	return int(float64(len([]rune(text))) * 0.5 * float64(size) / 100 * 12700)
}

// generatePPTX writes a presentation as a PPTX package in the fixed profile.
func generatePPTX(p *Presentation, th Theme) ([]byte, error) {
	slides := make([]string, len(p.Slides))
	rels := make([]string, len(p.Slides))
	for i, slide := range p.Slides {
		xml, rel, err := slideXML(p, i, slide, th)
		if err != nil {
			return nil, err
		}
		slides[i] = xml
		rels[i] = rel
	}
	parts := [][2]string{
		{"[Content_Types].xml", pptContentTypes(len(slides))},
		{"_rels/.rels", pptRels},
		{"ppt/presentation.xml", pptPresentationXML(len(slides))},
		{"ppt/_rels/presentation.xml.rels", pptPresentationRels(len(slides))},
		{"ppt/slideMasters/slideMaster1.xml", pptSlideMasterXML},
		{"ppt/slideMasters/_rels/slideMaster1.xml.rels", pptSlideMasterRels},
		{"ppt/slideLayouts/slideLayout1.xml", pptSlideLayoutXML},
		{"ppt/slideLayouts/_rels/slideLayout1.xml.rels", pptSlideLayoutRels},
		{"ppt/theme/theme1.xml", pptThemeXML(th)},
		{"ppt/tableStyles.xml", pptTableStylesXML},
	}
	for i, slide := range slides {
		name := fmt.Sprintf("ppt/slides/slide%d.xml", i+1)
		parts = append(parts, [2]string{name, slide})
		parts = append(parts, [2]string{fmt.Sprintf("ppt/slides/_rels/slide%d.xml.rels", i+1), rels[i]})
	}
	return zipPackage(parts)
}

// pptShape is one positioned element on a slide: a text shape, a table frame
// or a rule, with its vertical slot.
type pptShape struct {
	y, cy int
	xml   string
}

// slideXML builds one slide and its relationships part. The slide title goes
// in the layout's title placeholder (the deck title when the slide has none
// on the first slide); the first text shape is the body placeholder; tables
// are real graphicFrame objects. Content that would run past the bottom of
// the slide is refused with the slide named.
func slideXML(p *Presentation, index int, slide Slide, th Theme) (string, string, error) {
	links := newLinkSet()
	var shapes []pptShape
	y := pptBodyY
	fit := func(cy int) error {
		if y+cy > pptFitBottom {
			return &FieldError{Field: fmt.Sprintf("presentation.slides[%d]", index), Problem: "the content does not fit on the slide; shorten it or split it into more slides"}
		}
		return nil
	}
	// The slide title: the slide's own title block, else the deck title on
	// the first slide, else an empty placeholder (PowerPoint and screen
	// readers still see a title slot).
	titleText := ""
	titleUsed := -1
	for bi, block := range slide.Blocks {
		if block.Type == BlockTitle {
			titleText = block.Text
			titleUsed = bi
			break
		}
	}
	if titleText == "" && index == 0 && p.Title != "" {
		titleText = p.Title
	}
	var titleRuns string
	if titleText != "" {
		titleRuns = pptxRuns(parseInline(titleText), int(th.SlideTitle*100), true, th, links)
	} else {
		titleRuns = `<a:r><a:rPr lang="en-US" dirty="0"/></a:r>`
	}
	shapes = append(shapes, pptShape{y: pptTitleY, cy: pptTitleCY, xml: pptTitleShapeXML(titleRuns)})
	bodyPlaceholderUsed := false
	addTextShape := func(cy int, body string) error {
		if err := fit(cy); err != nil {
			return err
		}
		ph := ""
		if !bodyPlaceholderUsed {
			ph = `<p:ph idx="1"/>`
			bodyPlaceholderUsed = true
		}
		shapes = append(shapes, pptShape{y: y, cy: cy, xml: pptTextShapeXML(len(shapes)+2, y, cy, ph, body)})
		y += cy
		return nil
	}
	for bi, block := range slide.Blocks {
		if bi == titleUsed {
			// Already in the title placeholder. If the deck title also sits on
			// this slide, keep it as the first body line.
			if index == 0 && p.Title != "" && block.Text != p.Title {
				spans := parseInline(p.Title)
				cy := estimateCY(spans, int(th.SlideTitle*100)-400, 1) + pptLineCY(int(th.SlideTitle*100)-400)/2
				if err := addTextShape(cy, paragraphXML(spans, int(th.SlideTitle*100)-400, true, th, links, paraOpts{spacing: true})); err != nil {
					return "", "", err
				}
			}
			continue
		}
		switch block.Type {
		case BlockTitle:
			spans := parseInline(block.Text)
			cy := estimateCY(spans, int(th.SlideTitle*100), 1) + pptLineCY(int(th.SlideTitle*100))/2
			if err := addTextShape(cy, paragraphXML(spans, int(th.SlideTitle*100), true, th, links, paraOpts{spacing: true})); err != nil {
				return "", "", err
			}
		case BlockParagraph:
			spans := parseInline(block.Text)
			size := int(th.SlideBody * 100)
			cy := estimateCY(spans, size, 1) + pptLineCY(size)/2
			if err := addTextShape(cy, paragraphXML(spans, size, false, th, links, paraOpts{spacing: true})); err != nil {
				return "", "", err
			}
		case BlockBullets:
			var body strings.Builder
			lines := 0
			for _, bullet := range block.Bullets {
				spans := parseInline(bullet)
				lines += estimateLines(spans, int(th.SlideBody*100))
				body.WriteString(paragraphXML(spans, int(th.SlideBody*100), false, th, links, paraOpts{bullet: true}))
			}
			size := int(th.SlideBody * 100)
			cy := lines*pptLineCY(size) + pptLineCY(size)/2
			if err := addTextShape(cy, body.String()); err != nil {
				return "", "", err
			}
		case BlockTable:
			t := &mdTable{header: block.Header, rows: block.Table}
			if tableCols(block.Table) > pptMaxTableCols {
				// Too wide for a real table on a slide: aligned text lines.
				var body strings.Builder
				lines := 0
				size := int(th.SlideSmall * 100)
				for _, row := range block.Table {
					text := strings.Join(row, " | ")
					lines += len(text)/pptCharsPerLine(size) + 1
					body.WriteString(monoParagraphXML(text, size, th))
				}
				cy := lines*pptLineCY(size) + pptLineCY(size)/2
				if err := addTextShape(cy, body.String()); err != nil {
					return "", "", err
				}
			} else {
				frame, cy, err := tableFrameXML(t, y, th, links, len(shapes)+2)
				if err != nil {
					return "", "", &FieldError{Field: fmt.Sprintf("presentation.slides[%d]", index), Problem: err.Error()}
				}
				if err := fit(cy); err != nil {
					return "", "", err
				}
				shapes = append(shapes, pptShape{y: y, cy: cy, xml: frame})
				y += cy
			}
		}
	}
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` + "\n")
	b.WriteString(`<p:sld xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships" xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main"><p:cSld><p:spTree>`)
	b.WriteString(`<p:nvGrpSpPr><p:cNvPr id="1" name=""/><p:cNvGrpSpPr/><p:nvPr/></p:nvGrpSpPr><p:grpSpPr><a:xfrm><a:off x="0" y="0"/><a:ext cx="0" cy="0"/><a:chOff x="0" y="0"/><a:chExt cx="0" cy="0"/></a:xfrm></p:grpSpPr>`)
	for _, s := range shapes {
		b.WriteString(s.xml)
	}
	b.WriteString(`</p:spTree></p:cSld><p:clrMapOvr><a:masterClrMapping/></p:clrMapOvr></p:sld>`)
	return b.String(), pptSlideRels(links), nil
}

// pptTitleShapeXML builds the slide's title placeholder shape.
func pptTitleShapeXML(runs string) string {
	return fmt.Sprintf(`<p:sp><p:nvSpPr><p:cNvPr id="2" name="Title 1"/><p:cNvSpPr/><p:nvPr><p:ph type="title"/></p:nvPr></p:nvSpPr><p:spPr><a:xfrm><a:off x="%d" y="%d"/><a:ext cx="%d" cy="%d"/></a:xfrm><a:prstGeom prst="rect"><a:avLst/></a:prstGeom><a:noFill/></p:spPr><p:txBody><a:bodyPr wrap="square"/><a:lstStyle/><a:p>%s</a:p></p:txBody></p:sp>`,
		pptMarginX, pptTitleY, pptTextCX, pptTitleCY, runs)
}

// pptTextShapeXML builds one positioned text shape; ph is the placeholder
// element ("<p:ph idx="1"/>") for the body placeholder, else "".
func pptTextShapeXML(id, y, cy int, ph, body string) string {
	return fmt.Sprintf(`<p:sp><p:nvSpPr><p:cNvPr id="%d" name="Text %d"/><p:cNvSpPr txBox="1"/><p:nvPr>%s</p:nvPr></p:nvSpPr><p:spPr><a:xfrm><a:off x="%d" y="%d"/><a:ext cx="%d" cy="%d"/></a:xfrm><a:prstGeom prst="rect"><a:avLst/></a:prstGeom><a:noFill/></p:spPr><p:txBody><a:bodyPr wrap="square"/><a:lstStyle/>%s</p:txBody></p:sp>`,
		id, id-1, ph, pptMarginX, y, pptTextCX, cy, body)
}

// tableFrameXML builds a real a:tbl table in a graphicFrame at y, returning
// the XML and the frame's height in EMU. Column widths are content-weighted;
// the header row is filled and bold; rows keep their height and the caller
// refuses overflow.
func tableFrameXML(t *mdTable, y int, th Theme, links *linkSet, id int) (string, int, error) {
	rows := t.rows
	cols := tableCols(rows)
	if cols == 0 {
		return "", 0, nil
	}
	size := int(th.SlideSmall * 100)
	lineCY := pptLineCY(size)
	// Content-weighted column widths across the full text width.
	weights := make([]int, cols)
	for ci := range weights {
		weights[ci] = pptTableMinCol
	}
	for _, row := range rows {
		for ci := 0; ci < cols && ci < len(row); ci++ {
			if w := pptTextWidthEMU(row[ci], size) + 2*pptTableMarH; w > weights[ci] {
				weights[ci] = w
			}
		}
	}
	total := 0
	for _, w := range weights {
		total += w
	}
	widths := make([]int, cols)
	if total <= pptTextCX {
		for ci := range widths {
			widths[ci] = weights[ci] * pptTextCX / total
		}
	} else {
		excess := total - pptTextCX
		for ci := range widths {
			widths[ci] = weights[ci]
		}
		for excess > 0 {
			progressed := false
			for ci := range widths {
				if widths[ci] > pptTableMinCol && excess > 0 {
					cut := widths[ci] - pptTableMinCol
					if cut > excess {
						cut = excess
					}
					widths[ci] -= cut
					excess -= cut
					progressed = true
				}
			}
			if !progressed {
				break
			}
		}
	}
	// Row heights from wrapped line estimates.
	rowH := make([]int, len(rows))
	cy := 0
	for ri, row := range rows {
		h := lineCY + 2*pptTableMarV
		for ci := 0; ci < cols; ci++ {
			cell := ""
			if ci < len(row) {
				cell = row[ci]
			}
			avail := widths[ci] - 2*pptTableMarH
			lines := pptTextWidthEMU(cell, size)/avail + 1
			if lh := lines*lineCY + 2*pptTableMarV; lh > h {
				h = lh
			}
		}
		rowH[ri] = h
		cy += h
	}
	var b strings.Builder
	fmt.Fprintf(&b, `<p:graphicFrame><p:nvGraphicFramePr><p:cNvPr id="%d" name="Table %d"/><p:cNvGraphicFramePr><a:graphicFrameLocks noGrp="1"/></p:cNvGraphicFramePr><p:nvPr/></p:nvGraphicFramePr><p:xfrm><a:off x="%d" y="%d"/><a:ext cx="%d" cy="%d"/></p:xfrm><a:graphic><a:graphicData uri="http://schemas.openxmlformats.org/drawingml/2006/table"><a:tbl><a:tblPr firstRow="1" bandRow="1"><a:tableStyleId>%s</a:tableStyleId></a:tblPr><a:tblGrid>`,
		id, id-1, pptMarginX, y, pptTextCX, cy, pptTableStyleID)
	for ci := 0; ci < cols; ci++ {
		fmt.Fprintf(&b, `<a:gridCol w="%d"/>`, widths[ci])
	}
	b.WriteString(`</a:tblGrid>`)
	for ri, row := range rows {
		header := t.header && ri == 0
		fmt.Fprintf(&b, `<a:tr h="%d">`, rowH[ri])
		for ci := 0; ci < cols; ci++ {
			cell := ""
			if ci < len(row) {
				cell = row[ci]
			}
			spans := parseInline(cell)
			if header {
				for i := range spans {
					spans[i].bold = true
				}
			}
			align := "l"
			if ci < len(t.aligns) {
				align = t.aligns[ci]
			}
			algn := ""
			switch align {
			case "c":
				algn = ` algn="ctr"`
			case "r":
				algn = ` algn="r"`
			}
			fmt.Fprintf(&b, `<a:tc><a:txBody><a:bodyPr wrap="square" anchor="t" marL="%d" marR="%d" marT="%d" marB="%d"/><a:lstStyle/><a:p><a:pPr marL="0" indent="0"%s/>%s</a:p></a:txBody><a:tcPr marL="%d" marR="%d" marT="%d" marB="%d" anchor="t">`,
				pptTableMarH, pptTableMarH, pptTableMarV, pptTableMarV, algn, pptxRuns(spans, size, false, th, links), pptTableMarH, pptTableMarH, pptTableMarV, pptTableMarV)
			// Fill: header row accent-soft, banded body rows zebra — the
			// same phase as DOCX and PDF (even body row index).
			if (header && th.TableHeaderFill && th.AccentSoft != "") || (!header && th.Zebra != "" && ri%2 == 0) {
				fill := th.Zebra
				if header {
					fill = th.AccentSoft
				}
				fmt.Fprintf(&b, `<a:solidFill><a:srgbClr val="%s"/></a:solidFill>`, fill)
			}
			// Thin borders on every cell edge.
			for _, edge := range []string{"lnL", "lnT", "lnR", "lnB"} {
				fmt.Fprintf(&b, `<a:%s w="6350" cap="flat"><a:solidFill><a:srgbClr val="%s"/></a:solidFill></a:%s>`, edge, th.Border, edge)
			}
			b.WriteString(`</a:tcPr></a:tc>`)
		}
		b.WriteString(`</a:tr>`)
	}
	b.WriteString(`</a:tbl></a:graphicData></a:graphic></p:graphicFrame>`)
	return b.String(), cy, nil
}

// paraOpts controls one paragraph's pPr.
type paraOpts struct {
	bullet  bool   // real bullet
	ordered bool   // auto number
	lvl     int    // nesting level
	task    string // "☒ " or "☐ " prefix instead of a bullet
	quote   bool   // indented, muted
	code    bool   // monospace
	spacing bool   // space after the paragraph
}

// estimateLines estimates the wrapped line count of spans at a font size.
func estimateLines(spans []span, size int) int {
	text := spanText(spans)
	if text == "" {
		return 1
	}
	lines := 0
	for _, seg := range strings.Split(text, "\n") {
		lines += len(seg)/pptCharsPerLine(size) + 1
	}
	return lines
}

// estimateCY estimates a shape's height: wrapped lines plus half a line of
// trailing space.
func estimateCY(spans []span, size int, paras int) int {
	return estimateLines(spans, size)*pptLineCY(size)*paras + pptLineCY(size)/2
}

// pptxRuns builds the run elements for inline spans at a font size
// (hundredths of a point), in the theme's colours and fonts. Links get the
// accent colour, an underline and an hlinkClick relationship; code uses the
// mono typeface; strikethrough sets strike.
func pptxRuns(spans []span, size int, baseBold bool, th Theme, links *linkSet) string {
	var b strings.Builder
	for _, s := range spans {
		if s.text == "" {
			continue
		}
		attrs := fmt.Sprintf(`lang="en-US" sz="%d" dirty="0"`, size)
		if s.bold || baseBold {
			attrs += ` b="1"`
		}
		if s.italic {
			attrs += ` i="1"`
		}
		if s.strike {
			attrs += ` strike="sngStrike"`
		}
		font := fmt.Sprintf(`<a:latin typeface="%s"/>`, th.Sans)
		color := th.Ink
		if s.code {
			font = fmt.Sprintf(`<a:latin typeface="%s"/>`, th.Mono)
		}
		if s.link != "" {
			attrs += ` u="sng"`
			color = th.Accent
		}
		var inner strings.Builder
		fmt.Fprintf(&inner, `<a:solidFill><a:srgbClr val="%s"/></a:solidFill>%s`, color, font)
		if s.link != "" {
			fmt.Fprintf(&inner, `<a:hlinkClick r:id="%s"/>`, links.relID(s.link))
		}
		// Literal newlines become line breaks inside the run.
		parts := strings.Split(s.text, "\n")
		var text strings.Builder
		for i, p := range parts {
			if i > 0 {
				text.WriteString("<a:br/>")
			}
			fmt.Fprintf(&text, `<a:t>%s</a:t>`, xmlEscape(p))
		}
		fmt.Fprintf(&b, `<a:r><a:rPr %s>%s</a:rPr>%s</a:r>`, attrs, inner.String(), text.String())
	}
	return b.String()
}

// paragraphXML builds one a:p for styled spans according to opts.
func paragraphXML(spans []span, size int, baseBold bool, th Theme, links *linkSet, o paraOpts) string {
	ppr := ""
	switch {
	case o.task != "":
		ppr = `<a:pPr marL="285750" indent="-285750"><a:buNone/></a:pPr>`
		spans = append([]span{{text: o.task}}, spans...)
	case o.bullet:
		ppr = fmt.Sprintf(`<a:pPr marL="%d" indent="-285750" lvl="%d"><a:buFont typeface="%s"/><a:buChar char="•"/></a:pPr>`, 285750*(o.lvl+1), o.lvl, th.Sans)
	case o.ordered:
		ppr = fmt.Sprintf(`<a:pPr marL="%d" indent="-285750" lvl="%d"><a:buAutoNum type="arabicPeriod"/></a:pPr>`, 285750*(o.lvl+1), o.lvl)
	case o.quote:
		ppr = `<a:pPr marL="571500"/>`
	case o.code:
		ppr = `<a:pPr marL="285750"/>`
	case o.spacing:
		ppr = `<a:pPr><a:spcAft><a:spcPts val="600"/></a:spcAft></a:pPr>`
	}
	if o.quote || o.code {
		// Muted colour for quotes; mono for code.
		styled := make([]span, len(spans))
		for i, s := range spans {
			styled[i] = s
			if o.quote && s.link == "" {
				styled[i].italic = true
			}
			if o.code {
				styled[i].code = true
			}
		}
		spans = styled
	}
	return "<a:p>" + ppr + pptxRuns(spans, size, baseBold, th, links) + "</a:p>"
}

// monoParagraphXML builds one a:p in the theme's mono typeface (the fallback
// for tables too wide for a real table object, so the " | " separators align).
func monoParagraphXML(text string, size int, th Theme) string {
	return fmt.Sprintf(`<a:p><a:pPr><a:spcAft><a:spcPts val="200"/></a:spcAft></a:pPr><a:r><a:rPr lang="en-US" sz="%d" dirty="0"><a:solidFill><a:srgbClr val="%s"/></a:solidFill><a:latin typeface="%s"/></a:rPr><a:t>%s</a:t></a:r></a:p>`, size, th.Ink, th.Mono, xmlEscape(text))
}

// narrativeToPPTX projects narrative content to slides: one slide per Markdown
// heading section (rule heading-sections), or a single slide for plain text.
// The projected deck is validated against the presentation limits before
// generation, so oversized projections are refused with field errors.
func narrativeToPPTX(n *Narrative, th Theme) (Result, error) {
	var pres *Presentation
	var parseWarnings []string
	if n.Format == FormatMarkdown {
		pres, parseWarnings = markdownToPresentation(n.Content)
	} else {
		pres = &Presentation{Slides: []Slide{{Blocks: textBlocksToSlide(textBlocks(n.Content))}}}
	}
	if err := Validate(Input{Presentation: pres}); err != nil {
		return Result{}, err
	}
	data, err := generatePPTX(pres, th)
	if err != nil {
		return Result{}, err
	}
	warnings := []string{"fixed-profile PPTX: one slide per heading section, real tables up to 10 columns, text lines beyond; links render; images, raw HTML, transitions and free layout are not preserved"}
	warnings = append(warnings, parseWarnings...)
	return Result{Format: FormatPPTX, Fidelity: FidelityProjected, Rule: "heading-sections", Warnings: warnings, Bytes: data}, nil
}

// markdownToPresentation builds a deck with one slide per heading section.
// Content before the first heading forms its own slide. Inline styling
// survives through re-emitted Markdown in the block text.
func markdownToPresentation(content string) (*Presentation, []string) {
	blocks, warnings := parseMarkdown(content)
	pres := &Presentation{}
	var current *Slide
	flush := func() {
		if current != nil && len(current.Blocks) > 0 {
			pres.Slides = append(pres.Slides, *current)
		}
	}
	for _, block := range blocks {
		if block.kind == "heading" {
			flush()
			current = &Slide{Blocks: []Block{{Type: BlockTitle, Text: spansToMarkdown(block.spans)}}}
			continue
		}
		if current == nil {
			current = &Slide{}
		}
		current.Blocks = append(current.Blocks, mdBlockToBlock(block)...)
	}
	flush()
	if len(pres.Slides) == 0 {
		pres.Slides = []Slide{{Blocks: []Block{{Type: BlockParagraph, Text: content}}}}
	}
	return pres, warnings
}

// mdBlockToBlock maps a parsed Markdown block to slide blocks.
func mdBlockToBlock(block mdBlock) []Block {
	switch block.kind {
	case "para":
		return []Block{{Type: BlockParagraph, Text: spansToMarkdown(block.spans)}}
	case "list":
		var out []Block
		for _, line := range listFlat(block.list) {
			if line.ordered {
				// Ordered lists keep their numbers as literal prefixes.
				out = append(out, Block{Type: BlockParagraph, Text: line.prefix() + spansToMarkdown(line.spans)})
			} else {
				text := spansToMarkdown(line.spans)
				if line.task != nil {
					text = line.prefix() + text
				}
				out = append(out, Block{Type: BlockBullets, Bullets: []string{text}})
			}
		}
		if len(out) == 0 {
			out = append(out, Block{Type: BlockParagraph, Text: ""})
		}
		return out
	case "table":
		return []Block{{Type: BlockTable, Table: block.table.rows, Header: block.table.header}}
	case "quote":
		var paras []string
		for _, child := range block.blocks {
			if child.kind == "para" || child.kind == "heading" {
				paras = append(paras, spansToMarkdown(child.spans))
			}
		}
		if len(paras) == 0 {
			return nil
		}
		return []Block{{Type: BlockParagraph, Text: strings.Join(paras, "\n")}}
	case "code":
		var out []Block
		for _, line := range strings.Split(spanText(block.spans), "\n") {
			out = append(out, Block{Type: BlockParagraph, Text: "`" + line + "`"})
		}
		return out
	default: // hr and anything else structural: not represented on a slide
		return nil
	}
}

// textBlocksToSlide maps plain-text paragraph blocks to slide blocks.
func textBlocksToSlide(blocks []mdBlock) []Block {
	out := make([]Block, 0, len(blocks))
	for _, block := range blocks {
		out = append(out, mdBlockToBlock(block)...)
	}
	return out
}

// Fixed package parts for the PPTX writer. The slide layout carries a real
// title placeholder and a body placeholder so slides work in Outline view
// and with screen readers.
const pptRels = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="ppt/presentation.xml"/></Relationships>`

const pptSlideMasterXML = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<p:sldMaster xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships" xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main"><p:cSld><p:spTree><p:nvGrpSpPr><p:cNvPr id="1" name=""/><p:cNvGrpSpPr/><p:nvPr/></p:nvGrpSpPr><p:grpSpPr><a:xfrm><a:off x="0" y="0"/><a:ext cx="0" cy="0"/><a:chOff x="0" y="0"/><a:chExt cx="0" cy="0"/></a:xfrm></p:grpSpPr></p:spTree></p:cSld><p:clrMap bg1="lt1" tx1="dk1" bg2="lt2" tx2="dk2" accent1="accent1" accent2="accent2" accent3="accent3" accent4="accent4" accent5="accent5" accent6="accent6" hlink="hlink" folHlink="folHlink"/><p:sldLayoutIdLst><p:sldLayoutId id="2147483649" r:id="rId1"/></p:sldLayoutIdLst></p:sldMaster>`

const pptSlideMasterRels = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/slideLayout" Target="../slideLayouts/slideLayout1.xml"/><Relationship Id="rId2" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/theme" Target="../theme/theme1.xml"/></Relationships>`

const pptSlideLayoutXML = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<p:sldLayout xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships" xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main" type="blank" preserve="1"><p:cSld name="Blank"><p:spTree><p:nvGrpSpPr><p:cNvPr id="1" name=""/><p:cNvGrpSpPr/><p:nvPr/></p:nvGrpSpPr><p:grpSpPr><a:xfrm><a:off x="0" y="0"/><a:ext cx="0" cy="0"/><a:chOff x="0" y="0"/><a:chExt cx="0" cy="0"/></a:xfrm></p:grpSpPr><p:sp><p:nvSpPr><p:cNvPr id="2" name="Title 1"/><p:cNvSpPr><a:spLocks noGrp="1"/></p:cNvSpPr><p:nvPr><p:ph type="title"/></p:nvPr></p:nvSpPr><p:spPr><a:xfrm><a:off x="457200" y="274638"/><a:ext cx="11277600" cy="822960"/></a:xfrm><a:prstGeom prst="rect"><a:avLst/></a:prstGeom></p:spPr><p:txBody><a:bodyPr/><a:lstStyle/><a:p><a:endParaRPr lang="en-US"/></a:p></p:txBody></p:sp><p:sp><p:nvSpPr><p:cNvPr id="3" name="Content 1"/><p:cNvSpPr><a:spLocks noGrp="1"/></p:cNvSpPr><p:nvPr><p:ph idx="1"/></p:nvPr></p:nvSpPr><p:spPr><a:xfrm><a:off x="457200" y="1371600"/><a:ext cx="11277600" cy="5029200"/></a:xfrm><a:prstGeom prst="rect"><a:avLst/></a:prstGeom></p:spPr><p:txBody><a:bodyPr/><a:lstStyle/><a:p><a:endParaRPr lang="en-US"/></a:p></p:txBody></p:sp></p:spTree></p:cSld><p:clrMapOvr><a:masterClrMapping/></p:clrMapOvr></p:sldLayout>`

const pptSlideLayoutRels = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/slideMaster" Target="../slideMasters/slideMaster1.xml"/></Relationships>`

// pptSlideRels builds one slide's relationships: the layout, then one external
// relationship per collected hyperlink.
func pptSlideRels(links *linkSet) string {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` + "\n")
	b.WriteString(`<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/slideLayout" Target="../slideLayouts/slideLayout1.xml"/>`)
	for i, u := range links.urls {
		fmt.Fprintf(&b, `<Relationship Id="rId%d" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/hyperlink" Target="%s" TargetMode="External"/>`, 10+i, xmlEscape(u))
	}
	b.WriteString(`</Relationships>`)
	return b.String()
}

// pptThemeXML builds the theme part from the document theme: ink text, white
// background, the accent colour for accent1 and links, the theme font.
func pptThemeXML(th Theme) string {
	return `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` + "\n" +
		`<a:theme xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" name="Falco"><a:themeElements><a:clrScheme name="Falco">` +
		fmt.Sprintf(`<a:dk1><a:srgbClr val="%s"/></a:dk1><a:lt1><a:srgbClr val="%s"/></a:lt1><a:dk2><a:srgbClr val="%s"/></a:dk2><a:lt2><a:srgbClr val="%s"/></a:lt2>`, th.Ink, th.Paper, th.Ink, orWhite(th.Zebra, th.Paper)) +
		fmt.Sprintf(`<a:accent1><a:srgbClr val="%s"/></a:accent1><a:accent2><a:srgbClr val="%s"/></a:accent2><a:accent3><a:srgbClr val="%s"/></a:accent3><a:accent4><a:srgbClr val="%s"/></a:accent4><a:accent5><a:srgbClr val="%s"/></a:accent5><a:accent6><a:srgbClr val="%s"/></a:accent6><a:hlink><a:srgbClr val="%s"/></a:hlink><a:folHlink><a:srgbClr val="%s"/></a:folHlink>`,
			th.Accent, th.Muted, th.Muted, th.Muted, th.Muted, th.Muted, th.Accent, th.Muted) +
		`</a:clrScheme>` +
		fmt.Sprintf(`<a:fontScheme name="Falco"><a:majorFont><a:latin typeface="%s"/><a:ea typeface=""/><a:cs typeface=""/></a:majorFont><a:minorFont><a:latin typeface="%s"/><a:ea typeface=""/><a:cs typeface=""/></a:minorFont></a:fontScheme>`, th.Sans, th.Sans) +
		`<a:fmtScheme name="Falco"><a:fillStyleLst><a:solidFill><a:schemeClr val="phClr"/></a:solidFill><a:solidFill><a:schemeClr val="phClr"/></a:solidFill><a:solidFill><a:schemeClr val="phClr"/></a:solidFill></a:fillStyleLst><a:lnStyleLst><a:ln w="6350"><a:solidFill><a:schemeClr val="phClr"/></a:solidFill></a:ln><a:ln w="12700"><a:solidFill><a:schemeClr val="phClr"/></a:solidFill></a:ln><a:ln w="19050"><a:solidFill><a:schemeClr val="phClr"/></a:solidFill></a:ln></a:lnStyleLst><a:effectStyleLst><a:effectStyle><a:effectLst/></a:effectStyle><a:effectStyle><a:effectLst/></a:effectStyle><a:effectStyle><a:effectLst/></a:effectStyle></a:effectStyleLst><a:bgFillStyleLst><a:solidFill><a:schemeClr val="phClr"/></a:solidFill><a:solidFill><a:schemeClr val="phClr"/></a:solidFill><a:solidFill><a:schemeClr val="phClr"/></a:solidFill></a:bgFillStyleLst></a:fmtScheme></a:themeElements></a:theme>`
}

// orWhite returns hex when non-empty, else the paper colour.
func orWhite(hex, paper string) string {
	if hex == "" {
		return paper
	}
	return hex
}

// pptContentTypes builds the content-types part for a deck of n slides.
func pptContentTypes(n int) string {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` + "\n")
	b.WriteString(`<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"><Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/><Default Extension="xml" ContentType="application/xml"/>`)
	b.WriteString(`<Override PartName="/ppt/presentation.xml" ContentType="application/vnd.openxmlformats-officedocument.presentationml.presentation.main+xml"/>`)
	b.WriteString(`<Override PartName="/ppt/slideMasters/slideMaster1.xml" ContentType="application/vnd.openxmlformats-officedocument.presentationml.slideMaster+xml"/>`)
	b.WriteString(`<Override PartName="/ppt/slideLayouts/slideLayout1.xml" ContentType="application/vnd.openxmlformats-officedocument.presentationml.slideLayout+xml"/>`)
	b.WriteString(`<Override PartName="/ppt/theme/theme1.xml" ContentType="application/vnd.openxmlformats-officedocument.theme+xml"/>`)
	b.WriteString(`<Override PartName="/ppt/tableStyles.xml" ContentType="application/vnd.openxmlformats-officedocument.presentationml.tableStyles+xml"/>`)
	for i := 1; i <= n; i++ {
		fmt.Fprintf(&b, `<Override PartName="/ppt/slides/slide%d.xml" ContentType="application/vnd.openxmlformats-officedocument.presentationml.slide+xml"/>`, i)
	}
	b.WriteString(`</Types>`)
	return b.String()
}

// pptPresentationXML builds the presentation part listing master and slides.
func pptPresentationXML(n int) string {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` + "\n")
	b.WriteString(`<p:presentation xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships" xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main"><p:sldMasterIdLst><p:sldMasterId id="2147483648" r:id="rId1"/></p:sldMasterIdLst><p:sldIdLst>`)
	for i := 1; i <= n; i++ {
		fmt.Fprintf(&b, `<p:sldId id="%d" r:id="rId%d"/>`, 255+i, i+1)
	}
	b.WriteString(`</p:sldIdLst><p:sldSz cx="12192000" cy="6858000"/><p:notesSz cx="6858000" cy="9144000"/></p:presentation>`)
	return b.String()
}

// pptPresentationRels builds the presentation relationships part.
func pptPresentationRels(n int) string {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` + "\n")
	b.WriteString(`<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/slideMaster" Target="slideMasters/slideMaster1.xml"/>`)
	for i := 1; i <= n; i++ {
		fmt.Fprintf(&b, `<Relationship Id="rId%d" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/slide" Target="slides/slide%d.xml"/>`, i+1, i)
	}
	b.WriteString(`<Relationship Id="rId100" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/tableStyles" Target="tableStyles.xml"/>`)
	b.WriteString(`</Relationships>`)
	return b.String()
}

// pptTableStylesXML defines the one table style our decks reference: empty
// base formatting (cells carry explicit fills and borders), with the header
// row and banding flags on.
const pptTableStylesXML = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<p:tableStyleLst xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main" xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main" def="` + pptTableStyleID + `"><p:tableStyle styleId="` + pptTableStyleID + `" firstRow="1" bandRow="1"><a:wholeTbl><a:tblPr/><a:tcPr/></a:wholeTbl></p:tableStyle></p:tableStyleLst>`
