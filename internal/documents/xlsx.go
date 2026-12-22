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

// generateXLSX writes a workbook as an XLSX file. Sheet names must satisfy
// the spreadsheet format's own rules (at most 31 characters, no : \\ / ? * [ ]),
// which are checked here with a field error naming the sheet.
func generateXLSX(w *Workbook) ([]byte, error) {
	f := excelize.NewFile()
	defer func() { _ = f.Close() }()
	for i, sheet := range w.Sheets {
		if err := checkSheetName(sheet.Name); err != nil {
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
	}
	var buf bytes.Buffer
	if err := f.Write(&buf); err != nil {
		return nil, &FieldError{Field: "output", Problem: "xlsx generation failed: " + err.Error()}
	}
	return buf.Bytes(), nil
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

// checkSheetName enforces the spreadsheet format's sheet-name rules.
func checkSheetName(name string) error {
	if len(name) > 31 {
		return &FieldError{Field: "workbook.sheets.name", Problem: fmt.Sprintf("sheet name %q is over 31 characters, which XLSX does not allow", name)}
	}
	if strings.ContainsAny(name, ":\\/?*[]") {
		return &FieldError{Field: "workbook.sheets.name", Problem: fmt.Sprintf("sheet name %q contains a character XLSX does not allow (: \\ / ? * [ ])", name)}
	}
	return nil
}

// narrativeToXLSX projects narrative content to one sheet: the first Markdown
// table becomes the rows (rule first-markdown-table), or each line becomes one
// row in one column (rule one-row-per-line), exactly as the CSV projection.
// Cells are written as text; XLSX text cells need no CSV neutralisation.
func narrativeToXLSX(n *Narrative) (Result, error) {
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
	data, err := generateXLSX(wb)
	if err != nil {
		return Result{}, err
	}
	return Result{Format: FormatXLSX, Fidelity: FidelityProjected, Rule: rule, Warnings: warnings, Bytes: data}, nil
}
