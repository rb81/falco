// This file writes XLSX output with Excelize (pinned v2.11.1, BSD-3-Clause;
// v2.11.1 or later is required for the CVE-2026-107214 fix). A workbook input
// is its native format; a narrative projects to one sheet (the first Markdown
// table, or one row per line). Formula trees become formula strings here, at
// generation time, after validation: the model never sends raw formula
// strings, and Falco never computes results.
package documents

import (
	"bytes"
	"fmt"
	"strconv"
	"strings"

	"github.com/xuri/excelize/v2"
)

// generateXLSX writes a workbook as an XLSX file in the theme: the default
// font, a styled header row, thin borders around the used range, content-based
// column widths and a frozen header row. Sheet names must satisfy the
// spreadsheet format's own rules (at most 31 characters, no : \\ / ? * [ ]),
// which are checked here with a field error naming the sheet.
func generateXLSX(w *Workbook, th Theme) ([]byte, error) {
	f := excelize.NewFile()
	defer func() { _ = f.Close() }()
	if err := f.SetDefaultFont(th.Sans); err != nil {
		return nil, &FieldError{Field: "output", Problem: "xlsx: " + err.Error()}
	}
	headerStyle, dataStyle, err := xlsxStyles(f, th)
	if err != nil {
		return nil, &FieldError{Field: "output", Problem: "xlsx: " + err.Error()}
	}
	for i, sheet := range w.Sheets {
		if err := checkSheetName(sheet.Name, fmt.Sprintf("workbook.sheets[%d].name", i)); err != nil {
			return nil, err
		}
		if i == 0 {
			// NewFile starts with one default sheet; rename it instead of
			// adding a second.
			def := f.GetSheetName(0)
			if def != sheet.Name {
				if err := f.SetSheetName(def, sheet.Name); err != nil {
					return nil, &FieldError{Field: fmt.Sprintf("workbook.sheets[%d].name", i), Problem: err.Error()}
				}
			}
		} else {
			if _, err := f.NewSheet(sheet.Name); err != nil {
				return nil, &FieldError{Field: fmt.Sprintf("workbook.sheets[%d].name", i), Problem: err.Error()}
			}
		}
		for ri, row := range sheet.Rows {
			for ci, cell := range row {
				ref := colName(ci+1) + strconv.Itoa(ri+1)
				if err := setXLSXCell(f, sheet.Name, ref, cell, fmt.Sprintf("workbook.sheets[%d].rows[%d][%d]", i, ri, ci)); err != nil {
					return nil, err
				}
			}
		}
		if err := styleSheet(f, sheet, headerStyle, dataStyle, th); err != nil {
			return nil, &FieldError{Field: fmt.Sprintf("workbook.sheets[%d]", i), Problem: "xlsx: " + err.Error()}
		}
	}
	var buf bytes.Buffer
	if err := f.Write(&buf); err != nil {
		return nil, &FieldError{Field: "output", Problem: "xlsx generation failed: " + err.Error()}
	}
	return buf.Bytes(), nil
}

// xlsxStyles builds the two cell styles the sheets use: the header row (bold
// ink on the accent-soft fill, when the theme fills headers) and the data
// range (thin border in the theme's border colour).
func xlsxStyles(f *excelize.File, th Theme) (header, data int, err error) {
	border := []excelize.Border{
		{Type: "left", Color: th.Border, Style: 1},
		{Type: "right", Color: th.Border, Style: 1},
		{Type: "top", Color: th.Border, Style: 1},
		{Type: "bottom", Color: th.Border, Style: 1},
	}
	header = -1
	if th.TableHeaderFill && th.AccentSoft != "" {
		header, err = f.NewStyle(&excelize.Style{
			Font:      &excelize.Font{Bold: true, Color: th.Ink, Size: 11, Family: th.Sans},
			Fill:      excelize.Fill{Type: "pattern", Pattern: 1, Color: []string{th.AccentSoft}},
			Border:    border,
			Alignment: &excelize.Alignment{Horizontal: "left", Vertical: "center"},
		})
	} else {
		header, err = f.NewStyle(&excelize.Style{
			Font:      &excelize.Font{Bold: true, Color: th.Ink, Size: 11, Family: th.Sans},
			Border:    border,
			Alignment: &excelize.Alignment{Horizontal: "left", Vertical: "center"},
		})
	}
	if err != nil {
		return 0, 0, err
	}
	data, err = f.NewStyle(&excelize.Style{Border: border})
	if err != nil {
		return 0, 0, err
	}
	return header, data, nil
}

// styleSheet applies the header style to row 1, the border style to the used
// range, content-based column widths and a frozen header row.
func styleSheet(f *excelize.File, sheet Sheet, headerStyle, dataStyle int, th Theme) error {
	if len(sheet.Rows) == 0 {
		return nil
	}
	cols := 0
	for _, row := range sheet.Rows {
		if len(row) > cols {
			cols = len(row)
		}
	}
	lastRow := len(sheet.Rows)
	lastCol := colName(cols)
	if err := f.SetCellStyle(sheet.Name, "A1", lastCol+"1", headerStyle); err != nil {
		return err
	}
	if lastRow > 1 {
		if err := f.SetCellStyle(sheet.Name, "A2", fmt.Sprintf("%s%d", lastCol, lastRow), dataStyle); err != nil {
			return err
		}
	}
	// Column widths from the widest cell, bounded so a huge cell cannot make
	// a huge column.
	for ci := 0; ci < cols; ci++ {
		width := 8.0
		for _, row := range sheet.Rows {
			if ci < len(row) {
				if w := float64(len([]rune(cellDisplay(row[ci])))) + 2; w > width {
					width = w
				}
			}
		}
		if width > 60 {
			width = 60
		}
		if err := f.SetColWidth(sheet.Name, colName(ci+1), colName(ci+1), width); err != nil {
			return err
		}
	}
	// Freeze the header row.
	return f.SetPanes(sheet.Name, &excelize.Panes{
		Freeze:      true,
		Split:       false,
		XSplit:      0,
		YSplit:      1,
		TopLeftCell: "A2",
		ActivePane:  "bottomLeft",
	})
}

// cellDisplay renders a cell's text for width estimation (formulas as their
// rendered string).
func cellDisplay(c Cell) string {
	switch c.Type {
	case CellString, CellDate:
		return c.Text
	case CellNumber:
		return strconv.FormatFloat(*c.Number, 'g', -1, 64)
	case CellBoolean:
		if *c.Boolean {
			return "TRUE"
		}
		return "FALSE"
	case CellFormula:
		return "=" + formulaString(c.Formula)
	}
	return ""
}

// setXLSXCell writes one typed cell. Dates are written as ISO text; formula
// results are never computed or cached by Falco.
func setXLSXCell(f *excelize.File, sheet, ref string, c Cell, path string) error {
	var err error
	switch c.Type {
	case CellString, CellDate:
		err = f.SetCellStr(sheet, ref, c.Text)
	case CellNumber:
		err = f.SetCellValue(sheet, ref, *c.Number)
	case CellBoolean:
		err = f.SetCellBool(sheet, ref, *c.Boolean)
	case CellFormula:
		err = f.SetCellFormula(sheet, ref, formulaString(c.Formula))
	default:
		return &FieldError{Field: path + ".type", Problem: fmt.Sprintf("unknown cell type %q", c.Type)}
	}
	if err != nil {
		return &FieldError{Field: path, Problem: "xlsx: " + err.Error()}
	}
	return nil
}

// formulaString renders a validated formula tree as a spreadsheet formula
// string (without the leading "="). Only allowlisted operators and functions
// can appear; validation has already refused anything else.
func formulaString(f *Formula) string {
	args := make([]string, len(f.Args))
	for i, arg := range f.Args {
		switch {
		case arg.Number != nil:
			args[i] = strconv.FormatFloat(*arg.Number, 'g', -1, 64)
		case arg.Cell != "":
			args[i] = arg.Cell
		case arg.Range != "":
			args[i] = arg.Range
		case arg.Nested != nil:
			args[i] = formulaString(arg.Nested)
		}
	}
	switch f.Op {
	case "+", "-", "*", "/":
		return "(" + args[0] + f.Op + args[1] + ")"
	default:
		return f.Op + "(" + strings.Join(args, ",") + ")"
	}
}

// colName returns the spreadsheet column letters for a 1-based column number.
func colName(n int) string {
	name := ""
	for n > 0 {
		n--
		name = string(rune('A'+n%26)) + name
		n /= 26
	}
	return name
}

// checkSheetName enforces the spreadsheet format's own sheet-name rules: at
// most 31 characters and none of : \ / ? * [ ]. Validation applies the same
// rules to every workbook (see validateWorkbook), because a workbook always
// also produces an XLSX sidecar; the writer checks again as defense in depth.
func checkSheetName(name, field string) error {
	if len(name) > 31 {
		return &FieldError{Field: field, Problem: fmt.Sprintf("sheet name %q is over 31 characters, which XLSX does not allow", name)}
	}
	if strings.ContainsAny(name, ":\\/?*[]") {
		return &FieldError{Field: field, Problem: fmt.Sprintf("sheet name %q contains a character XLSX does not allow (: \\ / ? * [ ])", name)}
	}
	return nil
}

// narrativeToXLSX projects narrative content to one sheet: the first Markdown
// table becomes the rows (rule first-markdown-table), or each line becomes one
// row in one column (rule one-row-per-line), exactly as the CSV projection.
// Cells are written as text; XLSX text cells need no CSV neutralisation.
func narrativeToXLSX(n *Narrative, th Theme) (Result, error) {
	rows, rule, warnings, err := narrativeRows(n)
	if err != nil {
		return Result{}, err
	}
	cells := make([][]Cell, len(rows))
	for i, row := range rows {
		cells[i] = make([]Cell, len(row))
		for j, text := range row {
			cells[i][j] = Cell{Type: CellString, Text: text}
		}
	}
	wb := &Workbook{Sheets: []Sheet{{Name: "Sheet1", Rows: cells}}}
	if err := Validate(Input{Workbook: wb}); err != nil {
		return Result{}, err
	}
	data, err := generateXLSX(wb, th)
	if err != nil {
		return Result{}, err
	}
	return Result{Format: FormatXLSX, Fidelity: FidelityProjected, Rule: rule, Warnings: warnings, Bytes: data}, nil
}
