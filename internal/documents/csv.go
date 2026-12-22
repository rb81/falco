// This file writes CSV with standard quoting and neutralises text cells that a
// spreadsheet program could mistake for a formula. The neutralisation is
// visible (a leading apostrophe) and documented in docs/documents.md; some
// spreadsheet programs remove it when the file is saved.
package documents

import (
	"bytes"
	"encoding/csv"
	"unicode"
	"unicode/utf8"
)

// writeCSV serialises rows with standard CSV quoting. Every text cell passes
// through neutraliseCell first.
func writeCSV(rows [][]string) ([]byte, error) {
	var buf bytes.Buffer
	w := csv.NewWriter(&buf)
	for _, row := range rows {
		cells := make([]string, len(row))
		for i, cell := range row {
			cells[i] = neutraliseCell(cell)
		}
		if err := w.Write(cells); err != nil {
			return nil, err
		}
	}
	w.Flush()
	if err := w.Error(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// neutraliseCell prefixes a leading apostrophe when the first non-space
// character could start a formula in a spreadsheet program: =, +, -, @, a
// tab, CR or LF, or their full-width forms. "Space" means any Unicode space
// (ASCII space, NBSP U+00A0, figure space U+2007, narrow NBSP U+202F,
// ideographic space U+3000, ...) except tab/CR/LF, which are themselves
// formula-starting characters and are never skipped. Anything else is
// returned unchanged.
func neutraliseCell(cell string) string {
	i := 0
	for i < len(cell) {
		r, size := utf8.DecodeRuneInString(cell[i:])
		if !unicode.IsSpace(r) || r == '\t' || r == '\n' || r == '\r' {
			break
		}
		i += size
	}
	if i >= len(cell) {
		return cell
	}
	switch cell[i] {
	case '=', '+', '-', '@', '\t', '\r', '\n':
		return "'" + cell
	}
	r, _ := utf8.DecodeRuneInString(cell[i:])
	switch r {
	case '＝', '＋', '－', '＠':
		return "'" + cell
	}
	return cell
}
