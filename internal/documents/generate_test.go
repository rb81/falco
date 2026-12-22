// Tests for generation: every input kind with each Phase 1 output format,
// the projection rules and warnings, the no-op refusal and the failure paths.
package documents

import (
	"encoding/csv"
	"errors"
	"strings"
	"testing"
)

func narrativeIn(format Format, content string) Input {
	return Input{Narrative: &Narrative{Format: format, Content: content}}
}

func TestGenerateNoOpAndUnsupported(t *testing.T) {
	if _, err := Generate(narrativeIn(FormatMarkdown, "# Hi"), FormatMarkdown, Options{}); !errors.Is(err, ErrNoOp) {
		t.Fatalf("markdown to markdown: err=%v, want ErrNoOp", err)
	}
	if _, err := Generate(narrativeIn(FormatText, "hi"), FormatText, Options{}); !errors.Is(err, ErrNoOp) {
		t.Fatalf("text to text: err=%v, want ErrNoOp", err)
	}
	if _, err := Generate(narrativeIn(FormatText, "hi"), Format("odt"), Options{}); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("odt: err=%v, want ErrUnsupported", err)
	}
}

func TestGenerateNarrative(t *testing.T) {
	// Markdown to text keeps the bytes and warns.
	res, err := Generate(narrativeIn(FormatMarkdown, "# Hi\n\ntext"), FormatText, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if string(res.Bytes) != "# Hi\n\ntext" || res.Fidelity != FidelityFull || len(res.Warnings) != 1 {
		t.Fatalf("unexpected result: %+v", res)
	}

	// Text to Markdown keeps the bytes and warns.
	res, err = Generate(narrativeIn(FormatText, "plain"), FormatMarkdown, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if string(res.Bytes) != "plain" || len(res.Warnings) != 1 {
		t.Fatalf("unexpected result: %+v", res)
	}
}

func TestGenerateNarrativeToCSV(t *testing.T) {
	// A Markdown table becomes the rows; extra tables and outside content warn.
	md := "# Report\n\n| Name | Qty |\n| --- | --- |\n| a | 1 |\n| b | 2 |\n\ntext after\n\n| X |\n| --- |\n| y |\n"
	res, err := Generate(narrativeIn(FormatMarkdown, md), FormatCSV, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Fidelity != FidelityProjected || res.Rule != "first-markdown-table" {
		t.Fatalf("unexpected fidelity/rule: %+v", res)
	}
	if len(res.Warnings) != 2 {
		t.Fatalf("want 2 warnings, got %v", res.Warnings)
	}
	rows := readCSV(t, res.Bytes)
	if len(rows) != 3 || rows[0][0] != "Name" || rows[2][1] != "2" {
		t.Fatalf("unexpected rows: %v", rows)
	}

	// No table: one row per line. The blank line is kept as a blank CSV line
	// (csv.Reader skips blank lines on read-back, so check the raw bytes).
	res, err = Generate(narrativeIn(FormatMarkdown, "# Title\n\nsome text\n"), FormatCSV, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Rule != "one-row-per-line" {
		t.Fatalf("unexpected rule: %q", res.Rule)
	}
	if string(res.Bytes) != "# Title\n\nsome text\n" {
		t.Fatalf("unexpected bytes: %q", res.Bytes)
	}

	// Plain text: one row per line.
	res, err = Generate(narrativeIn(FormatText, "a\nb\n"), FormatCSV, Options{})
	if err != nil {
		t.Fatal(err)
	}
	rows = readCSV(t, res.Bytes)
	if len(rows) != 2 || rows[1][0] != "b" {
		t.Fatalf("unexpected rows: %v", rows)
	}
}

func TestGenerateWorkbookToCSV(t *testing.T) {
	// Single sheet: no name needed.
	res, err := Generate(Input{Workbook: validWorkbook()}, FormatCSV, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Fidelity != FidelityFull {
		t.Fatalf("unexpected fidelity: %v", res.Fidelity)
	}
	rows := readCSV(t, res.Bytes)
	if len(rows) != 1 || rows[0][0] != "a" || rows[0][1] != "1.5" || rows[0][2] != "TRUE" {
		t.Fatalf("unexpected rows: %v", rows)
	}

	// Several sheets: the caller must name one.
	w := validWorkbook()
	w.Sheets = append(w.Sheets, Sheet{Name: "Second", Rows: [][]Cell{{strCell("b")}}})
	if _, err := Generate(Input{Workbook: w}, FormatCSV, Options{}); err == nil {
		t.Fatal("multi-sheet export without a name accepted")
	}
	if _, err := Generate(Input{Workbook: w}, FormatCSV, Options{Sheet: "Nope"}); err == nil {
		t.Fatal("unknown sheet name accepted")
	}
	res, err = Generate(Input{Workbook: w}, FormatCSV, Options{Sheet: "Second"})
	if err != nil {
		t.Fatal(err)
	}
	rows = readCSV(t, res.Bytes)
	if len(rows) != 1 || rows[0][0] != "b" {
		t.Fatalf("unexpected rows: %v", rows)
	}

	// Formula cells are refused with the cell path named.
	w = validWorkbook()
	w.Sheets[0].Rows = [][]Cell{{{Type: CellFormula, Formula: &Formula{Op: "SUM", Args: []FormulaArg{{Range: "A1:A2"}}}}}}
	_, err = Generate(Input{Workbook: w}, FormatCSV, Options{})
	var fe *FieldError
	if !errors.As(err, &fe) || !strings.Contains(fe.Field, "rows[0][0]") {
		t.Fatalf("err=%v, want FieldError naming the cell", err)
	}
}

func TestGenerateWorkbookToMarkdownAndText(t *testing.T) {
	w := validWorkbook()
	w.Sheets = append(w.Sheets, Sheet{Name: "Second", Rows: [][]Cell{{numCell(2)}}})

	res, err := Generate(Input{Workbook: w}, FormatMarkdown, Options{})
	if err != nil {
		t.Fatal(err)
	}
	out := string(res.Bytes)
	if !strings.Contains(out, "## Sheet1") || !strings.Contains(out, "## Second") || !strings.Contains(out, "| a | 1.5 | TRUE |") {
		t.Fatalf("unexpected markdown:\n%s", out)
	}

	res, err = Generate(Input{Workbook: w}, FormatText, Options{})
	if err != nil {
		t.Fatal(err)
	}
	out = string(res.Bytes)
	if !strings.Contains(out, "--- sheet Sheet1 ---") || !strings.Contains(out, "a\t1.5\tTRUE") {
		t.Fatalf("unexpected text:\n%s", out)
	}
}

func TestGeneratePresentation(t *testing.T) {
	p := validPresentation()
	p.Slides[0].Blocks = append(p.Slides[0].Blocks,
		Block{Type: BlockParagraph, Text: "body"},
		Block{Type: BlockTable, Table: [][]string{{"h1", "h2"}, {"c1", "c2"}}},
	)

	res, err := Generate(Input{Presentation: p}, FormatMarkdown, Options{})
	if err != nil {
		t.Fatal(err)
	}
	out := string(res.Bytes)
	for _, want := range []string{"# Deck", "## Slide 1", "### Hello", "- one", "- two", "body", "| h1 | h2 |", "| --- | --- |", "| c1 | c2 |"} {
		if !strings.Contains(out, want) {
			t.Fatalf("markdown missing %q:\n%s", want, out)
		}
	}
	if res.Fidelity != FidelityFull || len(res.Warnings) != 0 {
		t.Fatalf("unexpected fidelity/warnings: %+v", res)
	}

	res, err = Generate(Input{Presentation: p}, FormatText, Options{})
	if err != nil {
		t.Fatal(err)
	}
	out = string(res.Bytes)
	if !strings.Contains(out, "--- slide 1 ---") || !strings.Contains(out, "h1 | h2") {
		t.Fatalf("unexpected text:\n%s", out)
	}

	// CSV is refused for presentations.
	if _, err := Generate(Input{Presentation: p}, FormatCSV, Options{}); err == nil {
		t.Fatal("presentation to CSV accepted")
	}
}

func TestGenerateValidatesFirst(t *testing.T) {
	// Invalid input never reaches a generator.
	bad := narrativeIn(FormatText, "\x00")
	if _, err := Generate(bad, FormatCSV, Options{}); err == nil {
		t.Fatal("invalid input generated")
	}
}

// readCSV parses generated CSV back for assertions.
func readCSV(t *testing.T, data []byte) [][]string {
	t.Helper()
	r := csv.NewReader(strings.NewReader(string(data)))
	r.FieldsPerRecord = -1
	rows, err := r.ReadAll()
	if err != nil {
		t.Fatalf("generated CSV does not parse: %v", err)
	}
	return rows
}

func TestFileName(t *testing.T) {
	cases := []struct {
		title string
		f     Format
		want  string
	}{
		{"report", FormatCSV, "report.csv"},
		{"report.csv", FormatCSV, "report.csv"},
		{"Report.CSV", FormatCSV, "Report.CSV"},
		{"", FormatMarkdown, "document.md"},
		{"  ", FormatText, "document.txt"},
		{"notes", FormatMarkdown, "notes.md"},
	}
	for _, tc := range cases {
		if got := FileName(tc.title, tc.f); got != tc.want {
			t.Errorf("FileName(%q, %q) = %q, want %q", tc.title, tc.f, got, tc.want)
		}
	}
	if Extension(FormatPDF) != ".pdf" || Extension(FormatDOCX) != ".docx" || Extension(FormatXLSX) != ".xlsx" || Extension(FormatPPTX) != ".pptx" {
		t.Error("office extensions wrong")
	}
	if Extension(Format("odt")) != "" {
		t.Error("odt extension should be empty: not a supported output")
	}
}

// TestWorkbookMarkdownEscapesCellStructure checks that raw cell text cannot
// inject fake table rows or columns in the Markdown projection: pipes and
// backslashes are backslash-escaped (and unescape on parse-back), and line
// breaks, which a table row cannot hold, become spaces. The text projection
// keeps one row per line the same way (line breaks and tabs become spaces).
func TestWorkbookMarkdownEscapesCellStructure(t *testing.T) {
	w := validWorkbook()
	w.Sheets = []Sheet{{Name: "S", Rows: [][]Cell{
		{strCell("a|b"), strCell("x\ny"), strCell(`c\d`), strCell("e\tf")},
	}}}

	res, err := Generate(Input{Workbook: w}, FormatMarkdown, Options{})
	if err != nil {
		t.Fatal(err)
	}
	out := string(res.Bytes)
	// Exactly one table row line: the pipe and newline in the cells did not
	// add rows or columns.
	rowLines := 0
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "| ") {
			rowLines++
		}
	}
	if rowLines != 1 {
		t.Fatalf("want 1 table row line, got %d:\n%s", rowLines, out)
	}
	if !strings.Contains(out, "| a\\|b | x y | c\\\\d | e\tf |") {
		t.Fatalf("row not escaped as expected:\n%s", out)
	}
	// The escaping holds on parse-back: the generated row parses as one row
	// of four cells (the escaped pipe did not create a fifth column), and
	// the line break in the cell became a space, as documented.
	row := strings.TrimSpace(strings.Split(out, "\n\n")[1])
	roundTrip := "| H1 | H2 | H3 | H4 |\n| --- | --- | --- | --- |\n" + row + "\n"
	blocks, _ := parseMarkdown(roundTrip)
	if len(blocks) != 1 || blocks[0].kind != "table" || len(blocks[0].table.rows) != 2 {
		t.Fatalf("round-trip did not parse as one data row: %+v", blocks)
	}
	cells := blocks[0].table.rows[1]
	if len(cells) != 4 || !strings.Contains(cells[0], "a") || !strings.Contains(cells[0], "b") ||
		cells[1] != "x y" || cells[3] != "e\tf" {
		t.Fatalf("round-trip cells = %q, want 4 cells with the original text", cells)
	}

	// The text projection keeps one row per line: newlines and tabs in cell
	// text become spaces, so no fake rows or columns appear.
	res, err = Generate(Input{Workbook: w}, FormatText, Options{})
	if err != nil {
		t.Fatal(err)
	}
	text := string(res.Bytes)
	wantText := "--- sheet S ---\na|b\tx y\tc\\d\te f\n\n"
	if text != wantText {
		t.Fatalf("text projection = %q, want %q", text, wantText)
	}
}

// TestPresentationTableBlockEscapesCells checks the presentation-to-Markdown
// pipe table escapes cell text the same way.
func TestPresentationTableBlockEscapesCells(t *testing.T) {
	p := validPresentation()
	p.Slides[0].Blocks = []Block{{Type: BlockTable, Table: [][]string{{"h1", "h2"}, {"a|b", "x"}}}}
	res, err := Generate(Input{Presentation: p}, FormatMarkdown, Options{})
	if err != nil {
		t.Fatal(err)
	}
	out := string(res.Bytes)
	if !strings.Contains(out, "| a\\|b | x |") {
		t.Fatalf("table block cell not escaped:\n%s", out)
	}
	rowLines := 0
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(line, "| ") {
			rowLines++
		}
	}
	if rowLines != 3 { // header, separator, one data row
		t.Fatalf("want 3 table lines, got %d:\n%s", rowLines, out)
	}
}
