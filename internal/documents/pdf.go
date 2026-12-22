// This file renders PDF output with go-pdf/fpdf (pinned v0.12.0, MIT licence)
// and the embedded DejaVu font family (regular, bold, oblique, bold-oblique
// and mono for code; permissive Bitstream Vera-derived licence, see
// font/LICENSE). The model never writes PDF syntax: it gives typed input and
// this file lays it out.
//
// A Markdown narrative renders as a formatted report: headings sized and
// bold, inline bold/italic/code, bullet lists and bordered table grids
// (rule markdown-report). Links, images and raw HTML are not rendered, which
// the result warning names. A plain-text narrative stays a plain report.
// Workbook and presentation inputs become content-only handouts with bold
// labels (rule content-handout). Content is never cut: the page cap and
// generation errors refuse instead.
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

	pdfFontFamily     = "DejaVu"
	pdfMonoFamily     = "DejaVuMono"
	pdfBodySize       = 10.0
	pdfMargin         = 15.0 // mm
	pdfPageWidth      = 210.0
	pdfTableFontSize  = 9.0
	pdfMaxTableCols   = 8
)

// pdfOp is one rendering operation: flowing styled text, a gap, or a table.
type pdfOp struct {
	kind   string // "text", "gap", "table"
	spans  []span
	size   float64
	bold   bool
	indent float64 // mm, added to the left margin
	table  [][]string
}

// renderPDF lays out ops as a paginated A4 report and returns the PDF bytes.
// Generation stops with a field error when the page cap would be exceeded.
func renderPDF(ops []pdfOp) ([]byte, error) {
	pdf := fpdf.New("P", "mm", "A4", "")
	pdf.SetMargins(pdfMargin, pdfMargin, pdfMargin)
	pdf.SetAutoPageBreak(true, pdfMargin)
	pdf.AddUTF8FontFromBytes(pdfFontFamily, "", dejavuSans)
	pdf.AddUTF8FontFromBytes(pdfFontFamily, "B", dejavuSansBold)
	pdf.AddUTF8FontFromBytes(pdfFontFamily, "I", dejavuSansOblique)
	pdf.AddUTF8FontFromBytes(pdfFontFamily, "BI", dejavuSansBoldOblique)
	pdf.AddUTF8FontFromBytes(pdfMonoFamily, "", dejavuSansMono)
	pdf.AddPage()
	for _, op := range ops {
		switch op.kind {
		case "gap":
			pdf.Ln(pdfLineHeight(op.size))
		case "text":
			writePDFText(pdf, op)
		case "table":
			renderPDFTable(pdf, op.table)
		}
		if pdf.PageNo() > MaxPDFPages {
			return nil, &FieldError{Field: "output", Problem: fmt.Sprintf("the PDF would exceed %d pages; shorten the content", MaxPDFPages)}
		}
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

// pdfLineHeight returns the line height in mm for a font size in points.
func pdfLineHeight(size float64) float64 {
	if size <= 0 {
		size = pdfBodySize
	}
	h := size * 0.45 // about 1.27 line spacing
	if h < 4 {
		h = 4
	}
	return h
}

// writePDFText writes one flowing text op with inline styles. fpdf's Write
// only advances the line when text wraps, so the op ends with Ln(-1) to move
// to the next line; the left margin is widened for indented ops so wrapped
// lines keep the indent. CellFormat checks the page-break trigger on every
// Write, so a full page breaks before the next op draws.
func writePDFText(pdf *fpdf.Fpdf, op pdfOp) {
	size := op.size
	if size <= 0 {
		size = pdfBodySize
	}
	written := false
	pdf.SetLeftMargin(pdfMargin + op.indent)
	pdf.SetX(pdfMargin + op.indent)
	for _, s := range op.spans {
		if s.text == "" {
			continue
		}
		family, style := pdfSpanFont(s, op.bold)
		pdf.SetFont(family, style, size)
		pdf.Write(pdfLineHeight(size), s.text)
		written = true
	}
	if written {
		pdf.Ln(-1) // next line; Write itself only moves x when text fits
		pdf.Ln(pdfLineHeight(size) * 0.35) // paragraph breathing room
	} else {
		pdf.Ln(pdfLineHeight(size))
	}
	pdf.SetLeftMargin(pdfMargin)
	pdf.SetX(pdfMargin)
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

// renderPDFTable draws a bordered grid with equal column widths. Cells are
// plain text (inline styles do not render inside table cells); a row's height
// follows its tallest cell. More than pdfMaxTableCols columns are refused by
// the caller's validation, not here.
func renderPDFTable(pdf *fpdf.Fpdf, rows [][]string) {
	cols := 0
	for _, row := range rows {
		if len(row) > cols {
			cols = len(row)
		}
	}
	if cols == 0 {
		return
	}
	w := (pdfPageWidth - 2*pdfMargin) / float64(cols)
	pdf.SetFont(pdfFontFamily, "", pdfTableFontSize)
	for _, row := range rows {
		x0, y0 := pdf.GetXY()
		maxY := y0
		for ci := 0; ci < cols; ci++ {
			text := ""
			if ci < len(row) {
				text = row[ci]
			}
			pdf.SetXY(pdfMargin+float64(ci)*w, y0)
			pdf.MultiCell(w, pdfLineHeight(pdfTableFontSize), text, "1", "L", false)
			if _, y := pdf.GetXY(); y > maxY {
				maxY = y
			}
		}
		pdf.SetXY(x0, maxY)
	}
	pdf.Ln(pdfLineHeight(pdfBodySize) * 0.5)
	pdf.SetFont(pdfFontFamily, "", pdfBodySize)
}

// generatePDF turns any input kind into a PDF. A Markdown narrative renders
// formatted (rule markdown-report); plain text stays a plain report; workbook
// and presentation inputs become content-only handouts with bold labels.
func generatePDF(in Input) (Result, error) {
	var ops []pdfOp
	res := Result{Format: FormatPDF}
	switch in.Kind() {
	case KindNarrative:
		n := in.Narrative
		if n.Format == FormatMarkdown {
			res.Fidelity = FidelityProjected
			res.Rule = "markdown-report"
			res.Warnings = []string{"links, images and raw HTML are not rendered; tables render as simple bordered grids with plain cells, or as text lines when wider than 8 columns"}
			ops = markdownPDFOps(n.Content)
		} else {
			res.Fidelity = FidelityFull
			ops = textPDFOps(n.Content)
		}
	case KindWorkbook:
		res.Fidelity = FidelityProjected
		res.Rule = "content-handout"
		res.Warnings = []string{"content-only handout: layout, styling and graphics are not rendered, and formula cells are refused"}
		var err error
		ops, err = workbookPDFOps(in.Workbook)
		if err != nil {
			return Result{}, err
		}
	case KindPresentation:
		res.Fidelity = FidelityProjected
		res.Rule = "content-handout"
		res.Warnings = []string{"content-only handout: layout, styling and graphics are not rendered"}
		ops = presentationPDFOps(in.Presentation)
	}
	data, err := renderPDF(ops)
	if err != nil {
		return Result{}, err
	}
	res.Bytes = data
	return res, nil
}

// markdownPDFOps builds render ops from Markdown blocks: sized bold headings,
// formatted paragraphs, indented bullets and bordered tables.
func markdownPDFOps(content string) []pdfOp {
	var ops []pdfOp
	for _, block := range parseMarkdownBlocks(content) {
		switch block.kind {
		case "h1", "h2", "h3":
			size := map[string]float64{"h1": 20, "h2": 16, "h3": 13}[block.kind]
			ops = append(ops, pdfOp{kind: "text", spans: parseInline(block.text), size: size, bold: true})
			ops = append(ops, pdfOp{kind: "gap", size: size * 0.5})
		case "para":
			ops = append(ops, pdfOp{kind: "text", spans: parseInline(block.text), size: pdfBodySize})
		case "bullets":
			for _, bullet := range block.bullets {
				ops = append(ops, pdfOp{kind: "text", spans: parseInline("• " + bullet), size: pdfBodySize, indent: 5})
			}
			ops = append(ops, pdfOp{kind: "gap", size: pdfBodySize * 0.5})
		case "table":
			if tableCols(block.table) > pdfMaxTableCols {
				// Wide tables render as plain text lines; a grid would be
				// unreadable at that width.
				for _, row := range block.table {
					ops = append(ops, pdfOp{kind: "text", spans: plainSpan(strings.Join(row, " | ")), size: pdfTableFontSize})
				}
			} else {
				ops = append(ops, pdfOp{kind: "table", table: block.table})
			}
			ops = append(ops, pdfOp{kind: "gap", size: pdfBodySize * 0.5})
		}
	}
	return ops
}

// tableCols returns the widest row's column count.
func tableCols(rows [][]string) int {
	cols := 0
	for _, row := range rows {
		if len(row) > cols {
			cols = len(row)
		}
	}
	return cols
}

// textPDFOps builds plain paragraph ops from unstructured text.
func textPDFOps(content string) []pdfOp {
	var ops []pdfOp
	for _, block := range textBlocks(content) {
		ops = append(ops, pdfOp{kind: "text", spans: plainSpan(block.text), size: pdfBodySize})
		ops = append(ops, pdfOp{kind: "gap", size: pdfBodySize * 0.5})
	}
	return ops
}

// workbookPDFOps builds handout ops: a bold label per sheet, then rows as
// plain text lines. Formula cells refuse the handout with the cell named.
func workbookPDFOps(w *Workbook) ([]pdfOp, error) {
	var ops []pdfOp
	for si, sheet := range w.Sheets {
		ops = append(ops, pdfOp{kind: "text", spans: plainSpan("Sheet: " + sheet.Name), size: 12, bold: true})
		rows, err := sheetRows(sheet, si)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			ops = append(ops, pdfOp{kind: "text", spans: plainSpan(strings.Join(row, " | ")), size: pdfTableFontSize})
		}
		ops = append(ops, pdfOp{kind: "gap", size: pdfBodySize})
	}
	return ops, nil
}

// presentationPDFOps builds handout ops: the deck title, a bold label per
// slide, then the blocks as plain text lines.
func presentationPDFOps(p *Presentation) []pdfOp {
	var ops []pdfOp
	if p.Title != "" {
		ops = append(ops, pdfOp{kind: "text", spans: plainSpan(p.Title), size: 16, bold: true})
		ops = append(ops, pdfOp{kind: "gap", size: pdfBodySize})
	}
	for si, slide := range p.Slides {
		ops = append(ops, pdfOp{kind: "text", spans: plainSpan(fmt.Sprintf("Slide %d", si+1)), size: 12, bold: true})
		for _, block := range slide.Blocks {
			switch block.Type {
			case BlockTitle:
				ops = append(ops, pdfOp{kind: "text", spans: plainSpan(block.Text), size: 13, bold: true})
			case BlockParagraph:
				ops = append(ops, pdfOp{kind: "text", spans: plainSpan(block.Text), size: pdfBodySize})
			case BlockBullets:
				for _, bullet := range block.Bullets {
					ops = append(ops, pdfOp{kind: "text", spans: plainSpan("• " + bullet), size: pdfBodySize, indent: 5})
				}
			case BlockTable:
				for _, row := range block.Table {
					ops = append(ops, pdfOp{kind: "text", spans: plainSpan(strings.Join(row, " | ")), size: pdfTableFontSize})
				}
			}
		}
		ops = append(ops, pdfOp{kind: "gap", size: pdfBodySize})
	}
	return ops
}
