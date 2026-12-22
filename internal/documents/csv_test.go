// Tests for CSV writing and neutralisation, and for the Markdown pipe-table
// parser used by the Markdown-to-CSV projection.
package documents

import (
	"strings"
	"testing"
)

func TestNeutraliseCell(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"=cmd", "'=cmd"},
		{"+cmd", "'+cmd"},
		{"-cmd", "'-cmd"},
		{"@cmd", "'@cmd"},
		{"\tcmd", "'\tcmd"},
		{"\rcmd", "'\rcmd"},
		{"\ncmd", "'\ncmd"},
		{"  =cmd", "'  =cmd"},
		{"　＝cmd", "'　＝cmd"}, // ideographic space, then full-width equals
		{"＝cmd", "'＝cmd"},
		{"＋cmd", "'＋cmd"},
		{"－cmd", "'－cmd"},
		{"＠cmd", "'＠cmd"},
		{"safe", "safe"},
		{"", ""},
		{"   ", "   "},
		{"a=b", "a=b"},
		{"1-2", "1-2"},
	}
	for _, tc := range cases {
		if got := neutraliseCell(tc.in); got != tc.want {
			t.Errorf("neutraliseCell(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestWriteCSVQuoting(t *testing.T) {
	data, err := writeCSV([][]string{{"a,b", `q"uote`, "line\nbreak", "=formula"}})
	if err != nil {
		t.Fatal(err)
	}
	out := string(data)
	for _, want := range []string{`"a,b"`, `"q""uote"`, `"line` + "\n" + `break"`, "'=formula"} {
		if !strings.Contains(out, want) {
			t.Fatalf("output missing %q:\n%q", want, out)
		}
	}
}

func TestParseMarkdownTables(t *testing.T) {
	content := "before\n\n| A | B |\n| --- | --- |\n| 1 | 2 |\n\nmid | stray\n\n| X |\n| --- |\n| y |\n\nafter\n"
	blocks, _ := parseMarkdown(content)
	var tables []*mdTable
	var outside []string
	for _, b := range blocks {
		if b.kind == "table" {
			tables = append(tables, b.table)
		} else if blockHasText(b) {
			outside = append(outside, blockText(b))
		}
	}
	if len(tables) != 2 {
		t.Fatalf("got %d tables, want 2", len(tables))
	}
	if len(tables[0].rows) != 2 || tables[0].rows[0][0] != "A" || tables[0].rows[1][1] != "2" {
		t.Fatalf("unexpected first table: %v", tables[0].rows)
	}
	if len(tables[1].rows) != 2 || tables[1].rows[0][0] != "X" || tables[1].rows[1][0] != "y" {
		t.Fatalf("unexpected second table: %v", tables[1].rows)
	}
	// The stray line containing '|' but not part of a table stays outside.
	joined := strings.Join(outside, "\n")
	if !strings.Contains(joined, "before") || !strings.Contains(joined, "mid | stray") || !strings.Contains(joined, "after") {
		t.Fatalf("unexpected outside content: %q", joined)
	}
}

func TestParseMarkdownTablesNone(t *testing.T) {
	blocks, _ := parseMarkdown("# Title\n\nno tables here\n")
	tables := 0
	outside := false
	for _, b := range blocks {
		if b.kind == "table" {
			tables++
		} else if blockHasText(b) {
			outside = true
		}
	}
	if tables != 0 {
		t.Fatalf("got %d tables, want 0", tables)
	}
	if !outside {
		t.Fatal("outside content not detected")
	}
}

// TestNeutraliseCellUnicodeSpaces checks that any Unicode space — NBSP
// (U+00A0), figure space (U+2007), narrow NBSP (U+202F), ideographic space —
// before a formula-starting character triggers the leading apostrophe, not
// just ASCII space and U+3000.
func TestNeutraliseCellUnicodeSpaces(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"\u00a0=cmd", "'\u00a0=cmd"}, // NBSP then equals
		{"\u2007=cmd", "'\u2007=cmd"}, // figure space
		{"\u202f=cmd", "'\u202f=cmd"}, // narrow no-break space
		{"\u00a0\u202f@cmd", "'\u00a0\u202f@cmd"},
		{"\u00a0safe", "\u00a0safe"}, // space then safe text: unchanged
		{"\u2007\u3000-1", "'\u2007\u3000-1"},
	}
	for _, tc := range cases {
		if got := neutraliseCell(tc.in); got != tc.want {
			t.Errorf("neutraliseCell(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
