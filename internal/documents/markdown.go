// This file finds pipe tables in Markdown content for the Markdown-to-CSV
// projection. A table is a header row, a separator row of dashes, then body
// rows; every line of a table contains a '|'. The parser is deliberately
// small: it supports the plain pipe-table shape and nothing else.
package documents

import "strings"

// parseMarkdownTables returns the tables found in the content (each a list of
// rows of cells) and the lines outside any table.
func parseMarkdownTables(content string) (tables [][][]string, outside []string) {
	lines := strings.Split(content, "\n")
	for i := 0; i < len(lines); {
		if isTableRow(lines[i]) && i+1 < len(lines) && isSeparatorRow(lines[i+1]) {
			rows := [][]string{splitTableRow(lines[i])}
			i += 2 // header and separator
			for i < len(lines) && isTableRow(lines[i]) {
				rows = append(rows, splitTableRow(lines[i]))
				i++
			}
			tables = append(tables, rows)
			continue
		}
		outside = append(outside, lines[i])
		i++
	}
	return tables, outside
}

// isTableRow reports whether a line could be a table row: non-blank and
// containing a '|'.
func isTableRow(line string) bool {
	return strings.TrimSpace(line) != "" && strings.Contains(line, "|")
}

// isSeparatorRow reports whether a line is a table separator: cells of only
// dashes, colons and spaces.
func isSeparatorRow(line string) bool {
	cells := splitTableRow(line)
	if len(cells) == 0 {
		return false
	}
	for _, cell := range cells {
		if !isSeparatorCell(cell) {
			return false
		}
	}
	return true
}

// isSeparatorCell reports whether one separator cell is only dashes, colons
// and spaces, with at least one dash.
func isSeparatorCell(cell string) bool {
	cell = strings.TrimSpace(cell)
	if cell == "" {
		return false
	}
	hasDash := false
	for _, r := range cell {
		switch r {
		case '-':
			hasDash = true
		case ':', ' ':
		default:
			return false
		}
	}
	return hasDash
}

// splitTableRow splits one table line into trimmed cells, dropping the empty
// cells outside the outer pipes.
func splitTableRow(line string) []string {
	line = strings.TrimSpace(line)
	line = strings.TrimPrefix(line, "|")
	line = strings.TrimSuffix(line, "|")
	parts := strings.Split(line, "|")
	for i, part := range parts {
		parts[i] = strings.TrimSpace(part)
	}
	return parts
}
