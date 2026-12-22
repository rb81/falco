// This file renders PDF output with go-pdf/fpdf (pinned v0.12.0, MIT licence)
// and the embedded DejaVu font family (regular, bold, oblique, bold-oblique
// and mono for code; permissive Bitstream Vera-derived licence, see
// font/LICENSE). The model never writes PDF syntax: it gives typed input and
// this file lays it out.
//
// A Markdown narrative renders as a formatted report: the theme's type scale
// and spacing, inline bold/italic/code/strikethrough, clickable links, list
// bullets with hanging indents, block quotes, code blocks, rules, and tables
// as content-weighted bordered grids whose header row repeats across pages
// (rule markdown-report). A plain-text narrative stays a plain report.
// Workbook and presentation inputs become content-only handouts (rule
// content-handout). Every page carries a footer with the document title and
// "Page X of Y"; headings add PDF outline bookmarks. Content is never cut:
// the page cap and generation errors refuse instead.
package documents

import (
	"bytes"
	_ "embed"
	"fmt"
	"strings"

	"codeberg.org/go-pdf/fpdf"
)

//go:embed font/DejaVuSans.ttf
var dejavuSans []byte

//go:embed font/DejaVuSans-Bold.ttf
var dejavuSansBold []byte

//go:embed font/DejaVuSans-Oblique.ttf
var dejavuSansOblique []byte

//go:embed font/DejaVuSans-BoldOblique.ttf
var dejavuSansBoldOblique []byte

//go:embed font/DejaVuSansMono.ttf
var dejavuSansMono []byte

const (
	// MaxPDFPages caps the pages one generated PDF may have.
	MaxPDFPages = 200

	pdfFontFamily   = "DejaVu"
	pdfMonoFamily   = "DejaVuMono"
	pdfMargin       = 20.0 // mm
	pdfPageWidth    = 210.0
	pdfPageHeight   = 297.0
	pdfBottomGap    = 18.0 // mm reserved for the footer
	pdfCellPadX     = 1.6  // mm, table cell horizontal padding
	pdfCellPadY     = 1.0  // mm, table cell vertical padding
	pdfMaxTableCols = 8    // wider tables render as text lines
	pdfMinColWidth  = 12.0 // mm
)

// pdfOp is one rendering operation: flowing styled text, a gap, a rule, or
// a table.
type pdfOp struct {
	kind        string // "text", "gap", "rule", "table"
	spans       []span
	size        float64
	bold        bool
	level       int     // heading level (1-6) for text ops; drives bookmarks
	indent      float64 // mm added to the left margin
	hanging     float64 // mm added to the left margin of wrapped lines only
	color       string  // hex override for the text (quotes use muted)
	spaceBefore float64 // mm of air before the op
	spaceAfter  float64 // mm of air after the op
	table       *mdTable
}

// pdfCtx carries the document being rendered: the fpdf instance, the theme,
// and the first generation error (the page cap can trip mid-flow).
type pdfCtx struct {
	pdf *fpdf.Fpdf
	th  Theme
	err error
}

// renderPDF lays out ops as a paginated A4 report and returns the PDF bytes.
// Generation stops with a field error when the page cap would be exceeded.
func renderPDF(ops []pdfOp, th Theme, title string) ([]byte, error) {
	pdf := fpdf.New("P", "mm", "A4", "")
	pdf.SetMargins(pdfMargin, pdfMargin, pdfMargin)
	pdf.SetAutoPageBreak(true, pdfBottomGap)
	pdf.AliasNbPages("{nb}")
	pdf.AddUTF8FontFromBytes(pdfFontFamily, "", dejavuSans)
	pdf.AddUTF8FontFromBytes(pdfFontFamily, "B", dejavuSansBold)
	pdf.AddUTF8FontFromBytes(pdfFontFamily, "I", dejavuSansOblique)
	pdf.AddUTF8FontFromBytes(pdfFontFamily, "BI", dejavuSansBoldOblique)
	pdf.AddUTF8FontFromBytes(pdfMonoFamily, "", dejavuSansMono)
	pdf.SetFooterFunc(func() {
		pdf.SetY(-12)
		pdf.SetFont(pdfFontFamily, "", th.Footer)
		r, g, b := rgb255(th.Muted)
		pdf.SetTextColor(r, g, b)
		pdf.CellFormat(0, 5, title, "0", 0, "L", false, 0, "")
		pdf.CellFormat(0, 5, fmt.Sprintf("Page %d of {nb}", pdf.PageNo()), "0", 0, "R", false, 0, "")
	})
	ctx := &pdfCtx{pdf: pdf, th: th}
	pdf.AddPage()
	for i, op := range ops {
		if op.kind == "text" && op.level > 0 && !pdfFits(ctx, op, nextOp(ops, i)) {
			// Keep a heading with at least the first line of what follows.
			pdf.AddPage()
			ctx.checkCap()
		}
		switch op.kind {
		case "gap":
			pdf.Ln(pdfLineHeight(op.size, th))
		case "rule":
			drawPDFRule(ctx, op)
		case "text":
			if op.level > 0 {
				pdf.Bookmark(spanText(op.spans), op.level-1, -1)
			}
			writePDFText(ctx, op)
		case "table":
			if err := renderPDFTable(ctx, op.table); err != nil {
				return nil, err
			}
		}
		if ctx.err != nil {
			return nil, ctx.err
		}
		ctx.checkCap()
		if !pdf.Ok() {
			return nil, &FieldError{Field: "output", Problem: "PDF generation failed: " + pdf.Error().Error()}
		}
	}
	var buf bytes.Buffer
	if err := pdf.Output(&buf); err != nil {
		return nil, &FieldError{Field: "output", Problem: "PDF generation failed: " + err.Error()}
	}
	return buf.Bytes(), nil
}

// checkCap records the page-cap error the first time it trips.
func (c *pdfCtx) checkCap() {
	if c.err == nil && c.pdf.PageNo() > MaxPDFPages {
		c.err = &FieldError{Field: "output", Problem: fmt.Sprintf("the PDF would exceed %d pages; shorten the content", MaxPDFPages)}
	}
}

// nextOp returns the op after i, or an empty op.
func nextOp(ops []pdfOp, i int) pdfOp {
	if i+1 < len(ops) {
		return ops[i+1]
	}
	return pdfOp{}
}

// pdfLineHeight returns the line height in mm for a font size in points.
func pdfLineHeight(size float64, th Theme) float64 {
	if size <= 0 {
		size = th.Body
	}
	h := size / 72 * 25.4 * th.LineFactor
	if h < 3.5 {
		h = 3.5
	}
	return h
}

// pdfContentWidth is the printable width in mm.
func pdfContentWidth() float64 {
	return pdfPageWidth - 2*pdfMargin
}

// pdfPageBreakY is the y at which a new line no longer fits.
func pdfPageBreakY() float64 {
	return pdfPageHeight - pdfBottomGap
}

// pdfFits reports whether op plus the first line of next would stay on the
// page; used for keep-with-next on headings.
func pdfFits(c *pdfCtx, op, next pdfOp) bool {
	lineH := pdfLineHeight(op.size, c.th)
	h := float64(pdfEstLines(c, op.spans, op.size, pdfContentWidth()-op.indent-op.hanging)) * lineH
	nextH := lineH * 0.5
	switch next.kind {
	case "text":
		nextH = pdfLineHeight(next.size, c.th)
	case "table":
		nextH = pdfLineHeight(c.th.Small, c.th) + 2*pdfCellPadY
	}
	return c.pdf.GetY()+h+nextH <= pdfPageBreakY()
}

// writePDFText flows one text op word by word with inline styles, so links,
// strikethrough lines and hanging indents can be drawn per word. Page breaks
// happen between lines, never inside one.
func writePDFText(c *pdfCtx, op pdfOp) {
	pdf, th := c.pdf, c.th
	size := op.size
	if size <= 0 {
		size = th.Body
	}
	lineH := pdfLineHeight(size, th)
	right := pdfPageWidth - pdfMargin
	firstX := pdfMargin + op.indent
	wrapX := firstX + op.hanging
	x, y := firstX, pdf.GetY()
	if op.spaceBefore > 0 && y > pdfMargin+1 {
		y += op.spaceBefore
		pdf.SetXY(x, y)
	}
	textHex := th.Ink
	if op.color != "" {
		textHex = op.color
	}
	// ensureVertical makes room for one more line: when it would not fit,
	// break the page first. Without this check fpdf's own auto page break
	// would fire inside CellFormat and desync the tracked y, pushing every
	// later line onto its own page.
	ensureVertical := func() {
		if y+lineH > pdfPageBreakY() {
			pdf.AddPage()
			c.checkCap()
			y = pdf.GetY()
			if x <= firstX+0.01 {
				x = firstX
			} else {
				x = wrapX
			}
		}
	}
	newline := func() {
		y += lineH
		ensureVertical()
		x = wrapX
		pdf.SetXY(x, y)
	}
	for _, s := range op.spans {
		if s.text == "" {
			continue
		}
		family, style := pdfSpanFont(s, op.bold)
		colHex := textHex
		if s.link != "" {
			colHex = th.Accent
			if style != "" {
				style += "U"
			} else {
				style = "U"
			}
		}
		pdf.SetFont(family, style, size)
		r, g, b := rgb255(colHex)
		pdf.SetTextColor(r, g, b)
		segs := strings.Split(s.text, "\n")
		for si, seg := range segs {
			// Place the whole segment in one operation when it fits on the
			// current line, so the PDF text layer keeps words together; only
			// wrap word by word when it does not fit.
			if w := pdf.GetStringWidth(seg); seg != "" && x+w <= right+0.01 {
				ensureVertical()
				pdf.SetXY(x, y)
				pdf.CellFormat(w+0.05, lineH, seg, "0", 0, "L", false, 0, "")
				if s.strike {
					dr, dg, db := rgb255(textHex)
					pdf.SetDrawColor(dr, dg, db)
					pdf.SetLineWidth(0.2)
					pdf.Line(x, y+lineH*0.62, x+w, y+lineH*0.62)
				}
				if s.link != "" {
					pdf.LinkString(x, y, w, lineH, s.link)
				}
				x += w
			} else {
				for _, tok := range splitWords(seg) {
					if tok == "" {
						continue
					}
					w := pdf.GetStringWidth(tok)
					if x+w > right+0.01 && x > wrapX+0.01 {
						newline()
					}
					ensureVertical()
					pdf.SetXY(x, y)
					pdf.CellFormat(w+0.05, lineH, tok, "0", 0, "L", false, 0, "")
					if s.strike {
						dr, dg, db := rgb255(textHex)
						pdf.SetDrawColor(dr, dg, db)
						pdf.SetLineWidth(0.2)
						pdf.Line(x, y+lineH*0.62, x+w, y+lineH*0.62)
					}
					if s.link != "" {
						pdf.LinkString(x, y, w, lineH, s.link)
					}
					x += w
				}
			}
			if si < len(segs)-1 {
				// A literal newline in the source is a forced line break.
				y += lineH
				if y+lineH > pdfPageBreakY() {
					pdf.AddPage()
					c.checkCap()
					y = pdf.GetY()
				}
				x = firstX
				pdf.SetXY(x, y)
			}
		}
	}
	pdf.SetXY(pdfMargin, y+lineH+op.spaceAfter)
}

// splitWords splits text into tokens, each a word with its trailing spaces.
func splitWords(s string) []string {
	var out []string
	for len(s) > 0 {
		i := strings.IndexByte(s, ' ')
		if i < 0 {
			out = append(out, s)
			break
		}
		j := i
		for j < len(s) && s[j] == ' ' {
			j++
		}
		out = append(out, s[:j])
		s = s[j:]
	}
	return out
}

// pdfSpanFont picks the font family and style for a span. Code spans use the
// monospace family; bold and italic combine into the BI style.
func pdfSpanFont(s span, baseBold bool) (family, style string) {
	if s.code {
		return pdfMonoFamily, ""
	}
	bold := s.bold || baseBold
	switch {
	case bold && s.italic:
		return pdfFontFamily, "BI"
	case bold:
		return pdfFontFamily, "B"
	case s.italic:
		return pdfFontFamily, "I"
	}
	return pdfFontFamily, ""
}

// pdfEstLines estimates how many lines spans take at a font size in a width
// in mm, wrapping greedily by measured word widths.
func pdfEstLines(c *pdfCtx, spans []span, size, width float64) int {
	if size <= 0 {
		size = c.th.Body
	}
	c.pdf.SetFont(pdfFontFamily, "", size)
	lines := 1
	x := 0.0
	for _, s := range spans {
		for _, seg := range strings.Split(s.text, "\n") {
			for _, tok := range splitWords(seg) {
				w := c.pdf.GetStringWidth(tok)
				if x+w > width && x > 0 {
					lines++
					x = 0
				}
				x += w
			}
			if strings.Contains(s.text, "\n") {
				lines++
				x = 0
			}
		}
	}
	return lines
}

// drawPDFRule draws a horizontal rule across the content width.
func drawPDFRule(c *pdfCtx, op pdfOp) {
	pdf, th := c.pdf, c.th
	y := pdf.GetY() + op.spaceBefore
	if y+2 > pdfPageBreakY() {
		pdf.AddPage()
		c.checkCap()
		y = pdf.GetY()
	}
	r, g, b := rgb255(th.Border)
	pdf.SetDrawColor(r, g, b)
	pdf.SetLineWidth(0.3)
	pdf.Line(pdfMargin, y+0.5, pdfPageWidth-pdfMargin, y+0.5)
	pdf.SetXY(pdfMargin, y+1.5+op.spaceAfter)
}

// renderPDFTable draws a bordered grid with content-weighted column widths, a
// filled bold header row repeated on every page, banded rows when the theme
// has a zebra colour, and rows kept whole across page breaks.
func renderPDFTable(c *pdfCtx, t *mdTable) error {
	pdf, th := c.pdf, c.th
	rows := t.rows
	if len(rows) == 0 {
		return nil
	}
	cols := tableCols(rows)
	if cols == 0 {
		return nil
	}
	size := th.Small
	lineH := pdfLineHeight(size, th)
	pdf.SetFont(pdfFontFamily, "", size)
	widths := pdfColumnWidths(c, rows, size, cols)
	dr, dg, db := rgb255(th.Border)
	pdf.SetDrawColor(dr, dg, db)
	pdf.SetLineWidth(0.2)
	ir, ig, ib := rgb255(th.Ink)
	alignOf := func(ci int) string {
		if ci < len(t.aligns) {
			switch t.aligns[ci] {
			case "c":
				return "C"
			case "r":
				return "R"
			}
		}
		return "L"
	}
	rowHeight := func(ri int) float64 {
		h := lineH + 2*pdfCellPadY
		for ci := 0; ci < cols; ci++ {
			cell := ""
			if ci < len(rows[ri]) {
				cell = rows[ri][ci]
			}
			if lh := float64(pdfEstLines(c, plainSpan(cell), size, widths[ci]-2*pdfCellPadX))*lineH + 2*pdfCellPadY; lh > h {
				h = lh
			}
		}
		return h
	}
	fillOf := func(ri int, header bool) (bool, string) {
		if header && th.TableHeaderFill && th.AccentSoft != "" {
			return true, th.AccentSoft
		}
		if !header && th.Zebra != "" && ri%2 == 0 {
			return true, th.Zebra
		}
		return false, ""
	}
	// drawRow draws one row at the current y; the caller guarantees it fits.
	drawRow := func(ri int, header bool) {
		rh := rowHeight(ri)
		y0 := pdf.GetY()
		if header {
			pdf.SetFont(pdfFontFamily, "B", size)
		} else {
			pdf.SetFont(pdfFontFamily, "", size)
		}
		pdf.SetTextColor(ir, ig, ib)
		for ci := 0; ci < cols; ci++ {
			cell := ""
			if ci < len(rows[ri]) {
				cell = rows[ri][ci]
			}
			x := pdfMargin + colOffset(widths, ci)
			if fill, hex := fillOf(ri, header); fill {
				fr, fg, fb := rgb255(hex)
				pdf.SetFillColor(fr, fg, fb)
				pdf.Rect(x, y0, widths[ci], rh, "F")
			}
			pdf.Rect(x, y0, widths[ci], rh, "D")
			pdf.SetXY(x+pdfCellPadX, y0+pdfCellPadY)
			pdf.MultiCell(widths[ci]-2*pdfCellPadX, lineH, cell, "0", alignOf(ci), false)
		}
		pdf.SetXY(pdfMargin, y0+rh)
	}
	// ensureSpace breaks the page when a row of height rh would not fit,
	// redrawing the header first on the fresh page.
	ensureSpace := func(rh float64, header bool) {
		if pdf.GetY()+rh > pdfPageBreakY() {
			pdf.AddPage()
			c.checkCap()
			if header && t.header && len(rows) > 0 {
				drawRow(0, true)
			}
		}
	}
	start := 0
	if t.header && len(rows) > 0 {
		rh := rowHeight(0)
		if rh > pdfPageBreakY()-pdfMargin {
			return &FieldError{Field: "output", Problem: "a table row is taller than a PDF page; shorten the cells"}
		}
		ensureSpace(rh, true)
		drawRow(0, true)
		start = 1
	}
	for ri := start; ri < len(rows); ri++ {
		rh := rowHeight(ri)
		if rh > pdfPageBreakY()-pdfMargin {
			return &FieldError{Field: "output", Problem: "a table row is taller than a PDF page; shorten the cells"}
		}
		ensureSpace(rh, true)
		drawRow(ri, false)
	}
	pdf.Ln(pdfLineHeight(th.Body, th) * 0.5)
	pdf.SetFont(pdfFontFamily, "", th.Body)
	return nil
}

// colOffset returns the x offset of column ci in mm.
func colOffset(widths []float64, ci int) float64 {
	off := 0.0
	for i := 0; i < ci; i++ {
		off += widths[i]
	}
	return off
}

// pdfColumnWidths computes content-weighted column widths in mm that sum to
// the content width, with a minimum per column.
func pdfColumnWidths(c *pdfCtx, rows [][]string, size float64, cols int) []float64 {
	avail := pdfContentWidth()
	weights := make([]float64, cols)
	for ci := range weights {
		weights[ci] = pdfMinColWidth
	}
	for _, row := range rows {
		for ci := 0; ci < cols && ci < len(row); ci++ {
			if w := c.pdf.GetStringWidth(row[ci]) + 2*pdfCellPadX; w > weights[ci] {
				weights[ci] = w
			}
		}
	}
	total := 0.0
	for _, w := range weights {
		total += w
	}
	out := make([]float64, cols)
	if total <= avail {
		// Stretch proportionally to fill the width.
		for ci := range out {
			out[ci] = weights[ci] / total * avail
		}
		return out
	}
	// Over full width: clamp each column to the minimum, then scale the rest.
	excess := total - avail
	for ci := range out {
		out[ci] = weights[ci]
	}
	for excess > 0 {
		progressed := false
		for ci := range out {
			if out[ci] > pdfMinColWidth && excess > 0 {
				cut := out[ci] - pdfMinColWidth
				if cut > excess {
					cut = excess
				}
				out[ci] -= cut
				excess -= cut
				progressed = true
			}
		}
		if !progressed {
			break
		}
	}
	return out
}

// generatePDF turns any input kind into a PDF. A Markdown narrative renders
// formatted (rule markdown-report); plain text stays a plain report; workbook
// and presentation inputs become content-only handouts with bold labels.
func generatePDF(in Input, opts Options, th Theme) (Result, error) {
	var ops []pdfOp
	res := Result{Format: FormatPDF}
	switch in.Kind() {
	case KindNarrative:
		n := in.Narrative
		if n.Format == FormatMarkdown {
			res.Fidelity = FidelityProjected
			res.Rule = "markdown-report"
			res.Warnings = []string{"table cells render as plain text; tables wider than 8 columns render as text lines"}
			var parseWarnings []string
			ops, parseWarnings = markdownPDFOps(n.Content, th)
			res.Warnings = append(res.Warnings, parseWarnings...)
		} else {
			res.Fidelity = FidelityFull
			ops = textPDFOps(n.Content, th)
		}
	case KindWorkbook:
		res.Fidelity = FidelityProjected
		res.Rule = "content-handout"
		res.Warnings = []string{"content-only handout: layout, styling and graphics are not rendered, and formula cells are refused"}
		var err error
		ops, err = workbookPDFOps(in.Workbook, th)
		if err != nil {
			return Result{}, err
		}
	case KindPresentation:
		res.Fidelity = FidelityProjected
		res.Rule = "content-handout"
		res.Warnings = []string{"content-only handout: layout, styling and graphics are not rendered"}
		ops = presentationPDFOps(in.Presentation, th)
	}
	data, err := renderPDF(ops, th, opts.Title)
	if err != nil {
		return Result{}, err
	}
	res.Bytes = data
	return res, nil
}

// markdownPDFOps builds render ops from Markdown blocks using the theme's
// type scale and spacing.
func markdownPDFOps(content string, th Theme) ([]pdfOp, []string) {
	blocks, warnings := parseMarkdown(content)
	var ops []pdfOp
	var emit func(b mdBlock, indent float64, color string)
	emit = func(b mdBlock, indent float64, color string) {
		switch b.kind {
		case "heading":
			size := th.H3
			switch {
			case b.level == 1:
				size = th.H1
			case b.level == 2:
				size = th.H2
			}
			ops = append(ops, pdfOp{kind: "text", spans: b.spans, size: size, bold: true, level: b.level,
				spaceBefore: pdfLineHeight(size, th) * th.HeadBeforeFactor, spaceAfter: pdfLineHeight(size, th) * th.HeadAfterFactor, indent: indent, color: color})
		case "para":
			ops = append(ops, pdfOp{kind: "text", spans: b.spans, size: th.Body, indent: indent, color: color,
				spaceAfter: pdfLineHeight(th.Body, th) * th.ParaAfterFactor})
		case "list":
			for _, line := range listFlat(b.list) {
				spans := append([]span{{text: line.prefix()}}, line.spans...)
				ops = append(ops, pdfOp{kind: "text", spans: spans, size: th.Body, indent: indent + 5*float64(line.depth), hanging: 4, color: color})
			}
			ops = append(ops, pdfOp{kind: "gap", size: th.Body * th.ParaAfterFactor})
		case "table":
			if tableCols(b.table.rows) > pdfMaxTableCols {
				// Wide tables render as plain text lines; a grid would be
				// unreadable at that width.
				for _, row := range b.table.rows {
					ops = append(ops, pdfOp{kind: "text", spans: plainSpan(strings.Join(row, " | ")), size: th.Small, indent: indent, color: color})
				}
			} else {
				ops = append(ops, pdfOp{kind: "table", table: b.table})
			}
			ops = append(ops, pdfOp{kind: "gap", size: th.Body * th.ParaAfterFactor})
		case "quote":
			for _, child := range b.blocks {
				emit(child, indent+5, th.Muted)
			}
		case "code":
			ops = append(ops, pdfOp{kind: "text", spans: b.spans, size: th.Small, indent: indent + 4, color: color,
				spaceAfter: pdfLineHeight(th.Small, th) * th.ParaAfterFactor})
		case "hr":
			ops = append(ops, pdfOp{kind: "rule",
				spaceBefore: pdfLineHeight(th.Body, th) * th.ParaAfterFactor,
				spaceAfter:  pdfLineHeight(th.Body, th) * th.ParaAfterFactor})
		}
	}
	for _, b := range blocks {
		emit(b, 0, "")
	}
	return ops, warnings
}

// textPDFOps builds plain paragraph ops from unstructured text.
func textPDFOps(content string, th Theme) []pdfOp {
	var ops []pdfOp
	for _, block := range textBlocks(content) {
		ops = append(ops, pdfOp{kind: "text", spans: block.spans, size: th.Body,
			spaceAfter: pdfLineHeight(th.Body, th) * th.ParaAfterFactor})
	}
	return ops
}

// workbookPDFOps builds handout ops: a bold label per sheet, then rows as
// plain text lines. Formula cells refuse the handout with the cell named.
func workbookPDFOps(w *Workbook, th Theme) ([]pdfOp, error) {
	var ops []pdfOp
	for si, sheet := range w.Sheets {
		ops = append(ops, pdfOp{kind: "text", spans: plainSpan("Sheet: " + sheet.Name), size: th.H3, bold: true,
			spaceBefore: pdfLineHeight(th.H3, th) * th.HeadBeforeFactor, spaceAfter: pdfLineHeight(th.H3, th) * th.HeadAfterFactor})
		rows, err := sheetRows(sheet, si)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			ops = append(ops, pdfOp{kind: "text", spans: plainSpan(strings.Join(row, " | ")), size: th.Small})
		}
		ops = append(ops, pdfOp{kind: "gap", size: th.Body})
	}
	return ops, nil
}

// presentationPDFOps builds handout ops: the deck title, a bold label per
// slide, then the blocks as text or small tables.
func presentationPDFOps(p *Presentation, th Theme) []pdfOp {
	var ops []pdfOp
	if p.Title != "" {
		ops = append(ops, pdfOp{kind: "text", spans: plainSpan(p.Title), size: th.H2, bold: true,
			spaceAfter: pdfLineHeight(th.H2, th) * th.HeadAfterFactor})
	}
	for si, slide := range p.Slides {
		ops = append(ops, pdfOp{kind: "text", spans: plainSpan(fmt.Sprintf("Slide %d", si+1)), size: th.H3, bold: true,
			spaceBefore: pdfLineHeight(th.H3, th) * th.HeadBeforeFactor, spaceAfter: pdfLineHeight(th.H3, th) * th.HeadAfterFactor})
		for _, block := range slide.Blocks {
			switch block.Type {
			case BlockTitle:
				ops = append(ops, pdfOp{kind: "text", spans: parseInline(block.Text), size: th.H3, bold: true})
			case BlockParagraph:
				ops = append(ops, pdfOp{kind: "text", spans: parseInline(block.Text), size: th.Body,
					spaceAfter: pdfLineHeight(th.Body, th) * th.ParaAfterFactor})
			case BlockBullets:
				for _, bullet := range block.Bullets {
					ops = append(ops, pdfOp{kind: "text", spans: append([]span{{text: "- "}}, parseInline(bullet)...), size: th.Body, indent: 5, hanging: 4})
				}
			case BlockTable:
				t := &mdTable{header: block.Header, rows: block.Table}
				if tableCols(block.Table) > pdfMaxTableCols {
					for _, row := range block.Table {
						ops = append(ops, pdfOp{kind: "text", spans: plainSpan(strings.Join(row, " | ")), size: th.Small})
					}
				} else {
					ops = append(ops, pdfOp{kind: "table", table: t})
				}
			}
		}
		ops = append(ops, pdfOp{kind: "gap", size: th.Body})
	}
	return ops
}
