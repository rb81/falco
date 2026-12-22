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
	tables, outside := parseMarkdownTables(content)
	if len(tables) != 2 {
		t.Fatalf("got %d tables, want 2", len(tables))
	}
	if len(tables[0]) != 2 || tables[0][0][0] != "A" || tables[0][1][1] != "2" {
		t.Fatalf("unexpected first table: %v", tables[0])
	}
	if len(tables[1]) != 2 || tables[1][0][0] != "X" || tables[1][1][0] != "y" {
		t.Fatalf("unexpected second table: %v", tables[1])
	}
	// The stray line containing '|' but not part of a table stays outside.
	joined := strings.Join(outside, "\n")
	if !strings.Contains(joined, "before") || !strings.Contains(joined, "mid | stray") || !strings.Contains(joined, "after") {
		t.Fatalf("unexpected outside lines: %q", joined)
	}
}

func TestParseMarkdownTablesNone(t *testing.T) {
	tables, outside := parseMarkdownTables("# Title\n\nno tables here\n")
	if len(tables) != 0 {
		t.Fatalf("got %d tables, want 0", len(tables))
	}
	if !hasContent(outside) {
		t.Fatal("outside content not detected")
	}
}
