// This file renders PDF output with go-pdf/fpdf (pinned v0.12.0, MIT licence)
// and one embedded font, DejaVu Sans (permissive Bitstream Vera-derived
// licence; see font/LICENSE, kept with the font as its licence requires).
// The model never writes PDF syntax: it gives typed input and this file lays
// it out. Narrative becomes a paginated text report; workbook and
// presentation inputs become content-only handouts, named as such with a
// visible warning, because they are not spreadsheet or slide renderings.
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

const (
	// MaxPDFPages caps the pages one generated PDF may have.
	MaxPDFPages = 200

	pdfFontFamily = "DejaVu"
	pdfFontSize   = 10.0
	pdfLineHeight = 5.0  // mm
	pdfMargin     = 15.0 // mm
)

// renderPDF lays out paragraphs as a paginated A4 report and returns the PDF
// bytes. An empty paragraph becomes a blank line. Generation stops with a
// field error when the page cap would be exceeded.
func renderPDF(paragraphs []string) ([]byte, error) {
	pdf := fpdf.New("P", "mm", "A4", "")
	pdf.SetMargins(pdfMargin, pdfMargin, pdfMargin)
	pdf.SetAutoPageBreak(true, pdfMargin)
	pdf.AddUTF8FontFromBytes(pdfFontFamily, "", dejavuSans)
	pdf.SetFont(pdfFontFamily, "", pdfFontSize)
	pdf.AddPage()
	for _, para := range paragraphs {
		if para == "" {
			pdf.Ln(pdfLineHeight)
		} else {
			pdf.MultiCell(0, pdfLineHeight, para, "", "", false)
		}
		if pdf.PageNo() > MaxPDFPages {
			return nil, &FieldError{Field: "output", Problem: fmt.Sprintf("the PDF would exceed %d pages; shorten the content", MaxPDFPages)}
		}
	}
	if !pdf.Ok() {
		return nil, &FieldError{Field: "output", Problem: "PDF generation failed: " + pdf.Error().Error()}
	}
	var buf bytes.Buffer
	if err := pdf.Output(&buf); err != nil {
		return nil, &FieldError{Field: "output", Problem: "PDF generation failed: " + err.Error()}
	}
	return buf.Bytes(), nil
}

// generatePDF turns any input kind into a PDF. Narrative keeps its text whole
// (Markdown markers stay visible, with a warning). Workbook and presentation
// inputs become content-only handouts: every sheet or slide labelled, values
// and text in order, with a warning that layout and graphics are not rendered.
func generatePDF(in Input) (Result, error) {
	var paragraphs []string
	res := Result{Format: FormatPDF}
	switch in.Kind() {
	case KindNarrative:
		n := in.Narrative
		res.Fidelity = FidelityFull
		paragraphs = strings.Split(n.Content, "\n")
		if n.Format == FormatMarkdown {
			res.Warnings = []string{"Markdown markers are kept as visible plain text; the PDF is a text report, not a rendered document"}
		}
	case KindWorkbook:
		res.Fidelity = FidelityProjected
		res.Rule = "content-handout"
		res.Warnings = []string{"content-only handout: layout, styling and graphics are not rendered, and formula cells are refused"}
		for si, sheet := range in.Workbook.Sheets {
			paragraphs = append(paragraphs, "Sheet: "+sheet.Name)
			rows, err := sheetRows(sheet, si)
			if err != nil {
				return Result{}, err
			}
			for _, row := range rows {
				paragraphs = append(paragraphs, strings.Join(row, " | "))
			}
			paragraphs = append(paragraphs, "")
		}
	case KindPresentation:
		res.Fidelity = FidelityProjected
		res.Rule = "content-handout"
		res.Warnings = []string{"content-only handout: layout, styling and graphics are not rendered"}
		p := in.Presentation
		if p.Title != "" {
			paragraphs = append(paragraphs, p.Title, "")
		}
		for si, slide := range p.Slides {
			paragraphs = append(paragraphs, fmt.Sprintf("Slide %d", si+1))
			for _, block := range slide.Blocks {
				switch block.Type {
				case BlockTitle, BlockParagraph:
					paragraphs = append(paragraphs, block.Text)
				case BlockBullets:
					for _, bullet := range block.Bullets {
						paragraphs = append(paragraphs, "- "+bullet)
					}
				case BlockTable:
					for _, row := range block.Table {
						paragraphs = append(paragraphs, strings.Join(row, " | "))
					}
				}
			}
			paragraphs = append(paragraphs, "")
		}
	}
	data, err := renderPDF(paragraphs)
	if err != nil {
		return Result{}, err
	}
	res.Bytes = data
	return res, nil
}
