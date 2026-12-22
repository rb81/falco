// Tests for input validation: normal paths, exact limits and failure paths.
// Every failure must name the field and write nothing.
package documents

import (
	"errors"
	"strings"
	"testing"
)

func strCell(s string) Cell  { return Cell{Type: CellString, Text: s} }
func numCell(n float64) Cell { return Cell{Type: CellNumber, Number: &n} }
func boolCell(b bool) Cell   { return Cell{Type: CellBoolean, Boolean: &b} }

func validWorkbook() *Workbook {
	return &Workbook{Sheets: []Sheet{{
		Name: "Sheet1",
		Rows: [][]Cell{{strCell("a"), numCell(1.5), boolCell(true)}},
	}}}
}

func validPresentation() *Presentation {
	return &Presentation{
		Title: "Deck",
		Slides: []Slide{{Blocks: []Block{
			{Type: BlockTitle, Text: "Hello"},
			{Type: BlockBullets, Bullets: []string{"one", "two"}},
		}}},
	}
}

func TestValidateUnion(t *testing.T) {
	if err := Validate(Input{}); err == nil {
		t.Fatal("empty union accepted")
	}
	n := &Narrative{Format: FormatMarkdown, Content: "hi"}
	if err := Validate(Input{Narrative: n, Workbook: validWorkbook()}); err == nil {
		t.Fatal("two members accepted")
	}
	if err := Validate(Input{Narrative: n}); err != nil {
		t.Fatalf("valid narrative rejected: %v", err)
	}
}

func TestValidateNarrative(t *testing.T) {
	cases := []struct {
		name    string
		n       Narrative
		wantErr bool
	}{
		{"markdown ok", Narrative{Format: FormatMarkdown, Content: "# Hi\n"}, false},
		{"text ok", Narrative{Format: FormatText, Content: "plain"}, false},
		{"bad format", Narrative{Format: FormatCSV, Content: "x"}, true},
		{"over limit", Narrative{Format: FormatText, Content: strings.Repeat("a", MaxNarrativeBytes+1)}, true},
		{"at limit", Narrative{Format: FormatText, Content: strings.Repeat("a", MaxNarrativeBytes)}, false},
		{"invalid utf8", Narrative{Format: FormatText, Content: "\xff\xfe"}, true},
		{"control char", Narrative{Format: FormatText, Content: "a\x00b"}, true},
		{"newline allowed", Narrative{Format: FormatText, Content: "a\nb\tc\r"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := Validate(Input{Narrative: &tc.n})
			if (err != nil) != tc.wantErr {
				t.Fatalf("err=%v, wantErr=%v", err, tc.wantErr)
			}
		})
	}
}

func TestValidateWorkbookLimits(t *testing.T) {
	// Sheet count.
	w := validWorkbook()
	w.Sheets = make([]Sheet, MaxSheets+1)
	for i := range w.Sheets {
		w.Sheets[i] = Sheet{Name: "s" + string(rune('a'+i))}
	}
	if err := Validate(Input{Workbook: w}); err == nil {
		t.Fatal("too many sheets accepted")
	}

	// Duplicate sheet names.
	w = validWorkbook()
	w.Sheets = append(w.Sheets, Sheet{Name: "Sheet1"})
	if err := Validate(Input{Workbook: w}); err == nil {
		t.Fatal("duplicate sheet name accepted")
	}

	// Rows and columns.
	w = validWorkbook()
	w.Sheets[0].Rows = make([][]Cell, MaxRowsPerSheet+1)
	if err := Validate(Input{Workbook: w}); err == nil {
		t.Fatal("too many rows accepted")
	}
	w = validWorkbook()
	w.Sheets[0].Rows = [][]Cell{make([]Cell, MaxColsPerSheet+1)}
	if err := Validate(Input{Workbook: w}); err == nil {
		t.Fatal("too many columns accepted")
	}

	// Total cells.
	w = validWorkbook()
	row := make([]Cell, MaxColsPerSheet)
	for i := range row {
		row[i] = strCell("x")
	}
	w.Sheets[0].Rows = make([][]Cell, MaxRowsPerSheet)
	for i := range w.Sheets[0].Rows {
		w.Sheets[0].Rows[i] = row
	}
	if err := Validate(Input{Workbook: w}); err == nil {
		t.Fatal("too many cells accepted")
	}

	// Serialized size: four cells at the per-cell cap exceed the typed JSON cap.
	w = validWorkbook()
	big := make([]Cell, 4)
	for i := range big {
		big[i] = strCell(strings.Repeat("a", MaxCellBytes))
	}
	w.Sheets[0].Rows = [][]Cell{big}
	if err := Validate(Input{Workbook: w}); err == nil {
		t.Fatal("over-size serialized workbook accepted")
	}
}

func TestValidateCell(t *testing.T) {
	nan := 0.0
	nan = nan / nan // NaN
	inf := 1.0
	inf = inf / 0 // +Inf
	cases := []struct {
		name    string
		cell    Cell
		wantErr bool
	}{
		{"string ok", strCell("hi"), false},
		{"string over limit", strCell(strings.Repeat("a", MaxCellBytes+1)), true},
		{"number ok", numCell(3.5), false},
		{"number NaN", Cell{Type: CellNumber, Number: &nan}, true},
		{"number Inf", Cell{Type: CellNumber, Number: &inf}, true},
		{"number missing", Cell{Type: CellNumber}, true},
		{"boolean ok", boolCell(false), false},
		{"boolean missing", Cell{Type: CellBoolean}, true},
		{"date ok", Cell{Type: CellDate, Text: "2026-12-21"}, false},
		{"date bad", Cell{Type: CellDate, Text: "21/12/2026"}, true},
		{"mixed fields", Cell{Type: CellString, Text: "a", Number: &[]float64{1}[0]}, true},
		{"unknown type", Cell{Type: "currency", Text: "a"}, true},
		{"formula ok", Cell{Type: CellFormula, Formula: &Formula{Op: "SUM", Args: []FormulaArg{{Range: "A1:A3"}}}}, false},
		{"formula bad op", Cell{Type: CellFormula, Formula: &Formula{Op: "HYPERLINK", Args: []FormulaArg{{Cell: "A1"}}}}, true},
		{"formula bad ref", Cell{Type: CellFormula, Formula: &Formula{Op: "SUM", Args: []FormulaArg{{Cell: "A0"}}}}, true},
		{"formula ref out of range", Cell{Type: CellFormula, Formula: &Formula{Op: "SUM", Args: []FormulaArg{{Cell: "ZZ999"}}}}, true},
		{"formula bad range order", Cell{Type: CellFormula, Formula: &Formula{Op: "SUM", Args: []FormulaArg{{Range: "B2:A1"}}}}, true},
		{"formula arity", Cell{Type: CellFormula, Formula: &Formula{Op: "+", Args: []FormulaArg{{Cell: "A1"}}}}, true},
		{"formula raw string refused", Cell{Type: CellFormula, Formula: &Formula{Op: "SUM(A1:A3)"}}, true},
		{"formula arg mixed", Cell{Type: CellFormula, Formula: &Formula{Op: "SUM", Args: []FormulaArg{{Cell: "A1", Range: "A1:A2"}}}}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := validWorkbook()
			w.Sheets[0].Rows = [][]Cell{{tc.cell}}
			err := Validate(Input{Workbook: w})
			if (err != nil) != tc.wantErr {
				t.Fatalf("err=%v, wantErr=%v", err, tc.wantErr)
			}
		})
	}
}

func TestValidateFormulaDepth(t *testing.T) {
	// Build a formula nested deeper than the cap.
	f := &Formula{Op: "SUM", Args: []FormulaArg{{Number: &[]float64{1}[0]}}}
	for i := 0; i < maxFormulaDepth+2; i++ {
		f = &Formula{Op: "SUM", Args: []FormulaArg{{Nested: f}}}
	}
	w := validWorkbook()
	w.Sheets[0].Rows = [][]Cell{{{Type: CellFormula, Formula: f}}}
	if err := Validate(Input{Workbook: w}); err == nil {
		t.Fatal("over-deep formula accepted")
	}
}

func TestValidatePresentation(t *testing.T) {
	p := validPresentation()
	if err := Validate(Input{Presentation: p}); err != nil {
		t.Fatalf("valid presentation rejected: %v", err)
	}

	// Too many slides.
	p = validPresentation()
	p.Slides = make([]Slide, MaxSlides+1)
	for i := range p.Slides {
		p.Slides[i] = Slide{Blocks: []Block{{Type: BlockParagraph, Text: "x"}}}
	}
	if err := Validate(Input{Presentation: p}); err == nil {
		t.Fatal("too many slides accepted")
	}

	// Block over the character cap.
	p = validPresentation()
	p.Slides[0].Blocks = []Block{{Type: BlockParagraph, Text: strings.Repeat("a", MaxBlockChars+1)}}
	if err := Validate(Input{Presentation: p}); err == nil {
		t.Fatal("over-long block accepted")
	}

	// Mixed block fields.
	p = validPresentation()
	p.Slides[0].Blocks = []Block{{Type: BlockTitle, Text: "t", Bullets: []string{"b"}}}
	if err := Validate(Input{Presentation: p}); err == nil {
		t.Fatal("mixed block fields accepted")
	}

	// Unknown block type.
	p = validPresentation()
	p.Slides[0].Blocks = []Block{{Type: "video"}}
	if err := Validate(Input{Presentation: p}); err == nil {
		t.Fatal("unknown block type accepted")
	}

	// Serialized size: seven slides at the block cap exceed the typed JSON cap.
	p = validPresentation()
	p.Slides[0].Blocks = []Block{{Type: BlockParagraph, Text: strings.Repeat("a", MaxBlockChars)}}
	for i := 0; i < 6; i++ {
		p.Slides = append(p.Slides, p.Slides[0])
	}
	if err := Validate(Input{Presentation: p}); err == nil {
		t.Fatal("over-size serialized presentation accepted")
	}
}

func TestValidateMeta(t *testing.T) {
	if err := ValidateMeta(Meta{Title: strings.Repeat("t", MaxTitleBytes), Description: strings.Repeat("d", MaxDescriptionBytes)}); err != nil {
		t.Fatalf("at-limit meta rejected: %v", err)
	}
	if err := ValidateMeta(Meta{Title: strings.Repeat("t", MaxTitleBytes+1)}); err == nil {
		t.Fatal("over-long title accepted")
	}
	if err := ValidateMeta(Meta{Description: strings.Repeat("d", MaxDescriptionBytes+1)}); err == nil {
		t.Fatal("over-long description accepted")
	}
	if err := ValidateMeta(Meta{Title: "a\x00b"}); err == nil {
		t.Fatal("control character in title accepted")
	}
}

func TestFieldErrorText(t *testing.T) {
	err := Validate(Input{Narrative: &Narrative{Format: FormatText, Content: "\x00"}})
	fe, ok := err.(*FieldError)
	if !ok {
		t.Fatalf("error is %T, want *FieldError", err)
	}
	if !strings.HasPrefix(fe.Error(), "documents: narrative.content: ") {
		t.Fatalf("unexpected error text: %q", fe.Error())
	}
}

// TestValidateNarrativeEmpty checks that empty or whitespace-only narrative
// content is refused with a field error naming narrative.content (an empty
// document would otherwise generate zero bytes and fault the Library saver).
func TestValidateNarrativeEmpty(t *testing.T) {
	for _, content := range []string{"", "   ", "\n\n", " \t\n "} {
		err := Validate(Input{Narrative: &Narrative{Format: FormatMarkdown, Content: content}})
		var fe *FieldError
		if !errors.As(err, &fe) || fe.Field != "narrative.content" {
			t.Fatalf("content %q: err=%v, want FieldError on narrative.content", content, err)
		}
		if _, err := Generate(Input{Narrative: &Narrative{Format: FormatText, Content: content}}, FormatCSV, Options{}); err == nil {
			t.Fatalf("content %q generated a file", content)
		}
	}
}

// TestValidateControlChars checks the precise control-character rules: C0
// and DEL are rejected, the C1 range (U+0080-U+009F) is rejected, and
// Unicode non-characters (U+FFFE, U+FFFF, and their plane variants) are
// rejected; tab, newline and carriage return stay allowed only where the
// field allows line breaks.
func TestValidateControlChars(t *testing.T) {
	bad := []string{
		"a\x00b", "a\x1fb", "a\x7fb", // C0 and DEL
		"a\u0080b", "a\u009fb", "a\u0085b", // C1 range, including NEL
		"a\ufffeb", "a\uffffb", "a\U0001FFFEb", "a\U0010FFFFb", // non-characters
	}
	for _, content := range bad {
		err := Validate(Input{Narrative: &Narrative{Format: FormatText, Content: content}})
		if err == nil {
			t.Errorf("content %q accepted, want refusal", content)
			continue
		}
		var fe *FieldError
		if !errors.As(err, &fe) || fe.Field != "narrative.content" {
			t.Errorf("content %q: err=%v, want FieldError on narrative.content", content, err)
		}
	}
	// Tab/LF/CR are still allowed in content (and rejected in a title, where
	// line breaks are not allowed).
	if err := Validate(Input{Narrative: &Narrative{Format: FormatText, Content: "a\nb\tc\r"}}); err != nil {
		t.Errorf("line breaks in content refused: %v", err)
	}
	if err := ValidateMeta(Meta{Title: "a\tb"}); err == nil {
		t.Error("tab in a title accepted")
	}
	if err := ValidateMeta(Meta{Title: "a\u00a0b"}); err != nil {
		t.Errorf("NBSP in a title refused: %v", err) // NBSP is not a control character
	}
	// NBSP and other non-control spaces pass content validation.
	if err := Validate(Input{Narrative: &Narrative{Format: FormatText, Content: "a\u00a0\u2007b"}}); err != nil {
		t.Errorf("NBSP/figure space in content refused: %v", err)
	}
}

// TestValidateWorkbookSheetNames checks that sheet names follow the XLSX
// writer's own rules (at most 31 characters, none of : \ / ? * [ ]) at
// validation time, with the field path named — a workbook always also
// produces an XLSX sidecar, so a bad name must be refused before anything is
// generated or saved, for every output format.
func TestValidateWorkbookSheetNames(t *testing.T) {
	bad := []string{"a:b", `a\b`, "a/b", "a?b", "a*b", "a[b", "a]b", strings.Repeat("s", 32)}
	for _, name := range bad {
		w := validWorkbook()
		w.Sheets[0].Name = name
		err := Validate(Input{Workbook: w})
		var fe *FieldError
		if !errors.As(err, &fe) || !strings.Contains(fe.Field, "sheets[0].name") {
			t.Errorf("name %q: err=%v, want FieldError naming workbook.sheets[0].name", name, err)
		}
		// Every output refuses it at validation, not just XLSX.
		if _, err := Generate(Input{Workbook: w}, FormatCSV, Options{}); err == nil {
			t.Errorf("name %q accepted for CSV output", name)
		}
	}
	// Valid names (including one exactly 31 characters) still pass.
	w := validWorkbook()
	w.Sheets[0].Name = strings.Repeat("s", 31)
	if err := Validate(Input{Workbook: w}); err != nil {
		t.Errorf("31-character name refused: %v", err)
	}
}
