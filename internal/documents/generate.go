// This file generates one file from a validated input. Each generator states
// its fidelity class and, for a lossy projection, the rule it used and plain
// language warnings for what was not kept. Nothing is trimmed silently.
package documents

import (
	"bytes"
	"encoding/csv"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Generate validates the input and produces one file in the target format.
// A narrative already in the target format is refused as a no-op; a workbook
// to XLSX or a presentation to PPTX is a creation, not a conversion, so it is
// allowed. A format the input kind does not project to is refused with a
// clear error naming the supported outputs.
func Generate(in Input, target Format, opts Options) (Result, error) {
	if err := Validate(in); err != nil {
		return Result{}, err
	}
	switch target {
	case FormatMarkdown, FormatText, FormatCSV, FormatPDF, FormatDOCX, FormatXLSX, FormatPPTX:
	default:
		return Result{}, fmt.Errorf("%w (%s)", ErrUnsupported, target)
	}
	th, err := themeFor(opts.Theme)
	if err != nil {
		return Result{}, err
	}
	var res Result
	switch in.Kind() {
	case KindNarrative:
		res, err = generateNarrative(in.Narrative, target, th, opts)
	case KindWorkbook:
		res, err = generateWorkbook(in.Workbook, target, opts, th)
	case KindPresentation:
		res, err = generatePresentation(in.Presentation, target, th, opts)
	}
	if err != nil {
		return Result{}, err
	}
	if err := checkOutput(&res); err != nil {
		return Result{}, err
	}
	return res, nil
}

// generateNarrative turns Markdown or text content into the target format.
func generateNarrative(n *Narrative, target Format, th Theme, opts Options) (Result, error) {
	if n.Format == target {
		return Result{}, ErrNoOp
	}
	res := Result{Format: target, Fidelity: FidelityFull}
	switch target {
	case FormatMarkdown:
		// Plain text labelled as Markdown: the bytes are kept as they are.
		res.Bytes = []byte(n.Content)
		if n.Format == FormatText {
			res.Warnings = []string{"the content is plain text; no Markdown formatting was added"}
		}
	case FormatText:
		res.Bytes = []byte(n.Content)
		if n.Format == FormatMarkdown {
			res.Warnings = []string{"Markdown markers are kept as visible plain text"}
		}
	case FormatCSV:
		return narrativeToCSV(n)
	case FormatPDF:
		return generatePDF(Input{Narrative: n}, opts, th)
	case FormatDOCX:
		return narrativeToDOCX(n, th)
	case FormatXLSX:
		return narrativeToXLSX(n, th)
	case FormatPPTX:
		return narrativeToPPTX(n, th)
	}
	return res, nil
}

// narrativeToCSV projects narrative content to CSV. A Markdown pipe table
// becomes the rows; without a table, each line becomes one row in one column.
// Extra tables and content outside the first table are named in warnings,
// never dropped silently.
func narrativeToCSV(n *Narrative) (Result, error) {
	rows, rule, warnings, err := narrativeRows(n)
	if err != nil {
		return Result{}, err
	}
	data, err := writeCSV(rows)
	if err != nil {
		return Result{}, err
	}
	return Result{Format: FormatCSV, Fidelity: FidelityProjected, Rule: rule, Warnings: warnings, Bytes: data}, nil
}

// narrativeRows projects narrative content to rows of text: the first
// Markdown pipe table, or one row per line. It returns the rows, the rule
// name and the warnings; CSV and XLSX both build on it.
func narrativeRows(n *Narrative) (rows [][]string, rule string, warnings []string, err error) {
	if n.Format == FormatMarkdown {
		blocks, _ := parseMarkdown(n.Content)
		var first *mdTable
		tables := 0
		outside := false
		for _, b := range blocks {
			if b.kind == "table" {
				tables++
				if first == nil {
					first = b.table
				}
			} else if blockHasText(b) {
				outside = true
			}
		}
		if first != nil {
			rule = "first-markdown-table"
			rows = first.rows
			for i := 1; i < tables; i++ {
				warnings = append(warnings, fmt.Sprintf("table %d after the first is not included", i+1))
			}
			if outside {
				warnings = append(warnings, "content outside the first table is not included")
			}
			return rows, rule, warnings, nil
		}
	}
	return oneRowPerLine(n.Content), "one-row-per-line", nil, nil
}

// oneRowPerLine makes one single-column row per line of content.
func oneRowPerLine(content string) [][]string {
	lines := strings.Split(content, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	rows := make([][]string, len(lines))
	for i, line := range lines {
		rows[i] = []string{line}
	}
	return rows
}

// generateWorkbook turns a workbook into CSV (one sheet, named by the caller
// when there are several), labelled Markdown or text, a PDF handout, or its
// native XLSX. Other formats are refused with the supported list named.
func generateWorkbook(w *Workbook, target Format, opts Options, th Theme) (Result, error) {
	switch target {
	case FormatCSV:
		si, sheet, err := pickSheet(w, opts.Sheet)
		if err != nil {
			return Result{}, err
		}
		rows, err := sheetRows(sheet, si)
		if err != nil {
			return Result{}, err
		}
		data, err := writeCSV(rows)
		if err != nil {
			return Result{}, err
		}
		return Result{Format: FormatCSV, Fidelity: FidelityFull, Bytes: data}, nil
	case FormatMarkdown, FormatText:
		var b strings.Builder
		for si, sheet := range w.Sheets {
			if target == FormatMarkdown {
				b.WriteString("## " + sheet.Name + "\n\n")
			} else {
				b.WriteString("--- sheet " + sheet.Name + " ---\n")
			}
			rows, err := sheetRows(sheet, si)
			if err != nil {
				return Result{}, err
			}
			for _, row := range rows {
				// Cell text is escaped so it cannot inject table structure
				// (a pipe would split the cell, a line break would split the
				// row) — see mdTableCell and textLineCell.
				cells := make([]string, len(row))
				for ci, cell := range row {
					if target == FormatMarkdown {
						cells[ci] = mdTableCell(cell)
					} else {
						cells[ci] = textLineCell(cell)
					}
				}
				if target == FormatMarkdown {
					b.WriteString("| " + strings.Join(cells, " | ") + " |\n")
				} else {
					b.WriteString(strings.Join(cells, "\t") + "\n")
				}
			}
			b.WriteString("\n")
		}
		return Result{Format: target, Fidelity: FidelityFull, Bytes: []byte(b.String())}, nil
	case FormatPDF:
		return generatePDF(Input{Workbook: w}, opts, th)
	case FormatXLSX:
		data, err := generateXLSX(w, th)
		if err != nil {
			return Result{}, err
		}
		return Result{Format: FormatXLSX, Fidelity: FidelityFull, Bytes: data}, nil
	default:
		return Result{}, &FieldError{Field: "format", Problem: fmt.Sprintf("a workbook does not project to %s; supported outputs: csv, markdown, text, pdf, xlsx", target)}
	}
}

// sheetRows renders every cell of a sheet as text, naming the exact cell in
// any error.
func sheetRows(sheet Sheet, si int) ([][]string, error) {
	rows := make([][]string, len(sheet.Rows))
	for ri, row := range sheet.Rows {
		rows[ri] = make([]string, len(row))
		for ci, cell := range row {
			text, err := cellText(cell, fmt.Sprintf("workbook.sheets[%d].rows[%d][%d]", si, ri, ci))
			if err != nil {
				return nil, err
			}
			rows[ri][ci] = text
		}
	}
	return rows, nil
}

// pickSheet returns the index and the sheet to export. With several sheets
// the caller must name one; Falco never picks silently.
func pickSheet(w *Workbook, name string) (int, Sheet, error) {
	if len(w.Sheets) == 1 && name == "" {
		return 0, w.Sheets[0], nil
	}
	for i, sheet := range w.Sheets {
		if sheet.Name == name {
			return i, sheet, nil
		}
	}
	if name == "" {
		names := make([]string, len(w.Sheets))
		for i, sheet := range w.Sheets {
			names[i] = sheet.Name
		}
		return 0, Sheet{}, &FieldError{Field: "sheet", Problem: fmt.Sprintf("name the sheet to export; the workbook has %d sheets: %s", len(w.Sheets), strings.Join(names, ", "))}
	}
	return 0, Sheet{}, &FieldError{Field: "sheet", Problem: fmt.Sprintf("no sheet named %q", name)}
}

// cellText renders one cell as text for CSV, Markdown and text output. Formula
// cells are refused: only the XLSX generator can hold them.
func cellText(c Cell, path string) (string, error) {
	switch c.Type {
	case CellString, CellDate:
		return c.Text, nil
	case CellNumber:
		return strconv.FormatFloat(*c.Number, 'g', -1, 64), nil
	case CellBoolean:
		if *c.Boolean {
			return "TRUE", nil
		}
		return "FALSE", nil
	case CellFormula:
		return "", &FieldError{Field: path, Problem: "formula cells need XLSX output; this format cannot hold them"}
	}
	panic("unreachable")
}

// generatePresentation turns a presentation into labelled Markdown or text, a
// PDF handout, or its native PPTX. CSV and the remaining formats are refused
// with the supported list named.
func generatePresentation(p *Presentation, target Format, th Theme, opts Options) (Result, error) {
	switch target {
	case FormatCSV:
		return Result{}, &FieldError{Field: "format", Problem: "a presentation projects to markdown, text, pdf or pptx, not csv"}
	case FormatPDF:
		return generatePDF(Input{Presentation: p}, opts, th)
	case FormatPPTX:
		data, err := generatePPTX(p, th)
		if err != nil {
			return Result{}, err
		}
		return Result{Format: FormatPPTX, Fidelity: FidelityFull, Bytes: data}, nil
	case FormatMarkdown, FormatText:
	default:
		return Result{}, &FieldError{Field: "format", Problem: fmt.Sprintf("a presentation does not project to %s; supported outputs: markdown, text, pdf, pptx", target)}
	}
	var b strings.Builder
	if p.Title != "" {
		if target == FormatMarkdown {
			b.WriteString("# " + p.Title + "\n\n")
		} else {
			b.WriteString(p.Title + "\n\n")
		}
	}
	for si, slide := range p.Slides {
		if target == FormatMarkdown {
			b.WriteString(fmt.Sprintf("## Slide %d\n\n", si+1))
		} else {
			b.WriteString(fmt.Sprintf("--- slide %d ---\n", si+1))
		}
		for _, block := range slide.Blocks {
			writeBlock(&b, block, target)
		}
		b.WriteString("\n")
	}
	return Result{Format: target, Fidelity: FidelityFull, Bytes: []byte(b.String())}, nil
}

// writeBlock appends one slide block in the target format.
func writeBlock(b *strings.Builder, block Block, target Format) {
	switch block.Type {
	case BlockTitle:
		if target == FormatMarkdown {
			b.WriteString("### " + block.Text + "\n\n")
		} else {
			b.WriteString(block.Text + "\n")
		}
	case BlockParagraph:
		b.WriteString(block.Text + "\n\n")
	case BlockBullets:
		for _, bullet := range block.Bullets {
			b.WriteString("- " + bullet + "\n")
		}
		b.WriteString("\n")
	case BlockTable:
		writeTableBlock(b, block.Table, target)
	}
}

// mdTableCell escapes raw cell text for a Markdown pipe table, so cell text
// cannot inject fake rows or columns: backslash and pipe are backslash-escaped
// (and unescape when the table is parsed back), and line breaks, which a
// table row cannot hold, become spaces.
func mdTableCell(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, "|", `\|`)
	s = strings.ReplaceAll(s, "\r\n", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "\r", " ")
	return s
}

// textLineCell renders raw cell text for the line-based text projection, where
// tab is the column separator: line breaks and tabs become spaces so one row
// stays one line and one column.
func textLineCell(s string) string {
	s = strings.ReplaceAll(s, "\r\n", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\t", " ")
	return s
}

// writeTableBlock appends a table block: a pipe table in Markdown, rows
// joined with " | " in text. Cell text is escaped the same way as the
// workbook projections, so it cannot inject structure.
func writeTableBlock(b *strings.Builder, table [][]string, target Format) {
	for ri, row := range table {
		cells := make([]string, len(row))
		for ci, cell := range row {
			if target == FormatMarkdown {
				cells[ci] = mdTableCell(cell)
			} else {
				cells[ci] = textLineCell(cell)
			}
		}
		if target == FormatMarkdown {
			b.WriteString("| " + strings.Join(cells, " | ") + " |\n")
			if ri == 0 {
				sep := make([]string, len(row))
				for i := range sep {
					sep[i] = "---"
				}
				b.WriteString("| " + strings.Join(sep, " | ") + " |\n")
			}
		} else {
			b.WriteString(strings.Join(cells, " | ") + "\n")
		}
	}
	b.WriteString("\n")
}

// checkOutput verifies a generated file before it is returned: the size cap
// and a sniff test that the bytes match the claimed format. The service never
// trusts a name or a declared type.
func checkOutput(res *Result) error {
	if len(res.Bytes) > MaxOutputBytes {
		return &FieldError{Field: "output", Problem: fmt.Sprintf("the generated file must be at most %d bytes", MaxOutputBytes)}
	}
	switch res.Format {
	case FormatMarkdown, FormatText:
		if !utf8.Valid(res.Bytes) || bytes.IndexByte(res.Bytes, 0) >= 0 {
			return &FieldError{Field: "output", Problem: "the generated text is not valid UTF-8"}
		}
	case FormatCSV:
		r := csv.NewReader(bytes.NewReader(res.Bytes))
		r.FieldsPerRecord = -1
		if _, err := r.ReadAll(); err != nil {
			return &FieldError{Field: "output", Problem: "the generated CSV does not parse"}
		}
	case FormatPDF:
		if !bytes.HasPrefix(res.Bytes, []byte("%PDF-")) {
			return &FieldError{Field: "output", Problem: "the generated file is not a PDF"}
		}
	case FormatDOCX:
		if !zipHasPart(res.Bytes, "word/document.xml") {
			return &FieldError{Field: "output", Problem: "the generated file is not a DOCX"}
		}
	case FormatXLSX:
		if !zipHasPart(res.Bytes, "xl/workbook.xml") {
			return &FieldError{Field: "output", Problem: "the generated file is not an XLSX"}
		}
	case FormatPPTX:
		if !zipHasPart(res.Bytes, "ppt/presentation.xml") {
			return &FieldError{Field: "output", Problem: "the generated file is not a PPTX"}
		}
	}
	if res.Format == FormatDOCX || res.Format == FormatXLSX || res.Format == FormatPPTX {
		// Beyond the sniff test: every XML part well-formed, every part
		// content-typed, so strict consumers accept the package.
		if err := checkZipPackage(res.Bytes); err != nil {
			return &FieldError{Field: "output", Problem: "the generated package is not valid: " + err.Error()}
		}
	}
	return nil
}
