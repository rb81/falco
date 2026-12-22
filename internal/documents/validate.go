// This file validates document input against the fixed limits before anything
// is generated. The input comes from a model, so nothing here trusts it:
// sizes, counts, types and references are all checked, and every failure names
// the exact field path with a plain-language fix.
package documents

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Fixed limits. They are constants so a hostile input cannot choose its own
// budget. They never raise any existing Falco limit.
const (
	// MaxNarrativeBytes caps inline narrative content (Markdown or text).
	MaxNarrativeBytes = 8 << 10
	// MaxTypedJSONBytes caps the serialized form of a workbook or
	// presentation given inline in one call.
	MaxTypedJSONBytes = 12 << 10
	// MaxSheets caps the sheets in one workbook.
	MaxSheets = 10
	// MaxRowsPerSheet caps the rows in one sheet.
	MaxRowsPerSheet = 1000
	// MaxColsPerSheet caps the columns in one row.
	MaxColsPerSheet = 50
	// MaxCellsTotal caps the cells in one workbook.
	MaxCellsTotal = 20000
	// MaxCellBytes caps one string or date cell.
	MaxCellBytes = 4 << 10
	// MaxSlides caps the slides in one presentation.
	MaxSlides = 50
	// MaxBlocksPerSlide caps the blocks in one slide.
	MaxBlocksPerSlide = 50
	// MaxBlockChars caps the text of one block, bullet or table cell.
	MaxBlockChars = 2000
	// MaxOutputBytes caps one generated file.
	MaxOutputBytes = 10 << 20
	// MaxTitleBytes caps a document title (the Library's rule).
	MaxTitleBytes = 255
	// MaxDescriptionBytes caps a document description (the Library's rule).
	MaxDescriptionBytes = 1000

	// maxFormulaDepth caps nesting inside one formula.
	maxFormulaDepth = 8
	// maxFormulaArgs caps the operands of one formula.
	maxFormulaArgs = 16
	// maxBulletsPerBlock caps the bullets in one bullets block.
	maxBulletsPerBlock = 50
	// maxTableRowsPerBlock and maxTableColsPerBlock cap a table block.
	maxTableRowsPerBlock = 50
	maxTableColsPerBlock = 50
)

// formulaOps lists the only operators and functions a formula may use.
// Arithmetic operators take exactly two operands; functions take one or more.
var formulaOps = map[string]int{
	"+": 2, "-": 2, "*": 2, "/": 2,
	"SUM": -1, "MIN": -1, "MAX": -1, "COUNT": -1, "AVERAGE": -1,
}

var (
	// refRegexp and rangeRegexp are the only reference shapes accepted.
	refRegexp   = regexp.MustCompile(`^[A-Z]{1,2}[1-9][0-9]{0,3}$`)
	rangeRegexp = regexp.MustCompile(`^[A-Z]{1,2}[1-9][0-9]{0,3}:[A-Z]{1,2}[1-9][0-9]{0,3}$`)
)

// Validate checks the whole input against the fixed limits. It returns a
// *FieldError naming the first problem found; nothing is generated on error.
func Validate(in Input) error {
	if in.Kind() == "" {
		return &FieldError{Field: "input", Problem: "exactly one of narrative, workbook or presentation must be set"}
	}
	switch in.Kind() {
	case KindNarrative:
		return validateNarrative(in.Narrative)
	case KindWorkbook:
		return validateWorkbook(in.Workbook)
	case KindPresentation:
		return validatePresentation(in.Presentation)
	}
	panic("unreachable")
}

// ValidateMeta checks a document's title and description against the Library's
// length and cleaning rules.
func ValidateMeta(m Meta) error {
	if err := checkText("title", m.Title, MaxTitleBytes, false); err != nil {
		return err
	}
	return checkText("description", m.Description, MaxDescriptionBytes, true)
}

// validateNarrative checks a narrative input: the format must be markdown or
// text and the content must be non-empty (an empty document would generate
// zero bytes and fault the file store) and pass the text checks.
func validateNarrative(n *Narrative) error {
	if n.Format != FormatMarkdown && n.Format != FormatText {
		return &FieldError{Field: "narrative.format", Problem: fmt.Sprintf("must be %q or %q", FormatMarkdown, FormatText)}
	}
	if strings.TrimSpace(n.Content) == "" {
		return &FieldError{Field: "narrative.content", Problem: "must not be empty or whitespace only"}
	}
	return checkText("narrative.content", n.Content, MaxNarrativeBytes, true)
}

// validateWorkbook checks a workbook input: sheet count and names, row and
// column counts, the total cell cap, every cell's type and value, and the
// serialized size.
func validateWorkbook(w *Workbook) error {
	if len(w.Sheets) < 1 || len(w.Sheets) > MaxSheets {
		return &FieldError{Field: "workbook.sheets", Problem: fmt.Sprintf("must have 1 to %d sheets", MaxSheets)}
	}
	names := make(map[string]bool, len(w.Sheets))
	cells := 0
	for si, sheet := range w.Sheets {
		path := fmt.Sprintf("workbook.sheets[%d]", si)
		if err := checkText(path+".name", sheet.Name, MaxTitleBytes, false); err != nil {
			return err
		}
		if sheet.Name == "" {
			return &FieldError{Field: path + ".name", Problem: "must not be empty"}
		}
		// A workbook always also produces an XLSX sidecar, so the sheet name
		// must satisfy the XLSX writer's own rules here too, not only when
		// XLSX itself is generated.
		if err := checkSheetName(sheet.Name, path+".name"); err != nil {
			return err
		}
		if names[sheet.Name] {
			return &FieldError{Field: path + ".name", Problem: fmt.Sprintf("duplicate sheet name %q", sheet.Name)}
		}
		names[sheet.Name] = true
		if len(sheet.Rows) > MaxRowsPerSheet {
			return &FieldError{Field: path + ".rows", Problem: fmt.Sprintf("must have at most %d rows", MaxRowsPerSheet)}
		}
		for ri, row := range sheet.Rows {
			if len(row) > MaxColsPerSheet {
				return &FieldError{Field: fmt.Sprintf("%s.rows[%d]", path, ri), Problem: fmt.Sprintf("must have at most %d columns", MaxColsPerSheet)}
			}
			for ci, cell := range row {
				cells++
				if cells > MaxCellsTotal {
					return &FieldError{Field: path + ".rows", Problem: fmt.Sprintf("must have at most %d cells in total", MaxCellsTotal)}
				}
				if err := validateCell(cell, fmt.Sprintf("%s.rows[%d][%d]", path, ri, ci)); err != nil {
					return err
				}
			}
		}
	}
	return checkSerializedSize("workbook", w)
}

// validateCell checks that a cell's value matches its declared type and that
// no other value field is set.
func validateCell(c Cell, path string) error {
	clearOthers := func() error {
		switch c.Type {
		case CellString, CellDate:
			if c.Number != nil || c.Boolean != nil || c.Formula != nil {
				return &FieldError{Field: path, Problem: "only the value field matching the type may be set"}
			}
		case CellNumber:
			if c.Text != "" || c.Boolean != nil || c.Formula != nil {
				return &FieldError{Field: path, Problem: "only the value field matching the type may be set"}
			}
		case CellBoolean:
			if c.Text != "" || c.Number != nil || c.Formula != nil {
				return &FieldError{Field: path, Problem: "only the value field matching the type may be set"}
			}
		case CellFormula:
			if c.Text != "" || c.Number != nil || c.Boolean != nil {
				return &FieldError{Field: path, Problem: "only the value field matching the type may be set"}
			}
		}
		return nil
	}
	switch c.Type {
	case CellString:
		if err := clearOthers(); err != nil {
			return err
		}
		return checkText(path, c.Text, MaxCellBytes, true)
	case CellNumber:
		if err := clearOthers(); err != nil {
			return err
		}
		if c.Number == nil || math.IsNaN(*c.Number) || math.IsInf(*c.Number, 0) {
			return &FieldError{Field: path, Problem: "must be a finite number"}
		}
	case CellBoolean:
		if err := clearOthers(); err != nil {
			return err
		}
		if c.Boolean == nil {
			return &FieldError{Field: path, Problem: "must set the boolean value"}
		}
	case CellDate:
		if err := clearOthers(); err != nil {
			return err
		}
		if _, err := time.Parse("2006-01-02", c.Text); err != nil {
			return &FieldError{Field: path, Problem: "must be a date as YYYY-MM-DD"}
		}
	case CellFormula:
		if err := clearOthers(); err != nil {
			return err
		}
		if c.Formula == nil {
			return &FieldError{Field: path, Problem: "must set the formula"}
		}
		return validateFormula(c.Formula, path, 0)
	default:
		return &FieldError{Field: path + ".type", Problem: fmt.Sprintf("unknown cell type %q", c.Type)}
	}
	return nil
}

// validateFormula checks a formula tree: allowlisted operators, operand
// counts, reference shapes and nesting depth. Raw formula strings never reach
// here; only this typed tree is accepted.
func validateFormula(f *Formula, path string, depth int) error {
	if depth > maxFormulaDepth {
		return &FieldError{Field: path, Problem: fmt.Sprintf("formula nesting must be at most %d deep", maxFormulaDepth)}
	}
	arity, ok := formulaOps[f.Op]
	if !ok {
		return &FieldError{Field: path + ".op", Problem: fmt.Sprintf("operator %q is not allowed; use +, -, *, / or SUM, MIN, MAX, COUNT, AVERAGE", f.Op)}
	}
	if len(f.Args) < 1 || len(f.Args) > maxFormulaArgs {
		return &FieldError{Field: path + ".args", Problem: fmt.Sprintf("must have 1 to %d operands", maxFormulaArgs)}
	}
	if arity > 0 && len(f.Args) != arity {
		return &FieldError{Field: path + ".args", Problem: fmt.Sprintf("operator %q takes exactly %d operands", f.Op, arity)}
	}
	for ai, arg := range f.Args {
		argPath := fmt.Sprintf("%s.args[%d]", path, ai)
		set := 0
		if arg.Number != nil {
			set++
		}
		if arg.Cell != "" {
			set++
		}
		if arg.Range != "" {
			set++
		}
		if arg.Nested != nil {
			set++
		}
		if set != 1 {
			return &FieldError{Field: argPath, Problem: "exactly one of number, cell, range or nested must be set"}
		}
		switch {
		case arg.Number != nil:
			if math.IsNaN(*arg.Number) || math.IsInf(*arg.Number, 0) {
				return &FieldError{Field: argPath, Problem: "must be a finite number"}
			}
		case arg.Cell != "":
			if _, _, ok := parseRef(arg.Cell); !ok {
				return &FieldError{Field: argPath, Problem: fmt.Sprintf("cell reference %q is invalid", arg.Cell)}
			}
		case arg.Range != "":
			if err := validateRange(arg.Range); err != nil {
				return &FieldError{Field: argPath, Problem: err.Error()}
			}
		case arg.Nested != nil:
			if err := validateFormula(arg.Nested, argPath+".nested", depth+1); err != nil {
				return err
			}
		}
	}
	return nil
}

// validateRange checks a range reference like "B2:D4".
func validateRange(s string) error {
	if !rangeRegexp.MatchString(s) {
		return fmt.Errorf("range reference %q is invalid", s)
	}
	parts := strings.SplitN(s, ":", 2)
	fc, fr, ok1 := parseRef(parts[0])
	tc, tr, ok2 := parseRef(parts[1])
	if !ok1 || !ok2 {
		return fmt.Errorf("range reference %q is invalid", s)
	}
	if fc > tc || fr > tr {
		return fmt.Errorf("range reference %q must run from the top-left to the bottom-right", s)
	}
	return nil
}

// parseRef parses a cell reference like "B2" into 1-based column and row,
// checking them against the sheet limits.
func parseRef(s string) (col, row int, ok bool) {
	if !refRegexp.MatchString(s) {
		return 0, 0, false
	}
	i := 0
	for i < len(s) && s[i] >= 'A' && s[i] <= 'Z' {
		col = col*26 + int(s[i]-'A'+1)
		i++
	}
	row, err := strconv.Atoi(s[i:])
	if err != nil || col < 1 || col > MaxColsPerSheet || row < 1 || row > MaxRowsPerSheet {
		return 0, 0, false
	}
	return col, row, true
}

// validatePresentation checks a presentation input: slide and block counts,
// every block's type and text, and the serialized size.
func validatePresentation(p *Presentation) error {
	if err := checkText("presentation.title", p.Title, MaxTitleBytes, false); err != nil {
		return err
	}
	if len(p.Slides) < 1 || len(p.Slides) > MaxSlides {
		return &FieldError{Field: "presentation.slides", Problem: fmt.Sprintf("must have 1 to %d slides", MaxSlides)}
	}
	for si, slide := range p.Slides {
		path := fmt.Sprintf("presentation.slides[%d]", si)
		if len(slide.Blocks) < 1 || len(slide.Blocks) > MaxBlocksPerSlide {
			return &FieldError{Field: path + ".blocks", Problem: fmt.Sprintf("must have 1 to %d blocks", MaxBlocksPerSlide)}
		}
		for bi, block := range slide.Blocks {
			if err := validateBlock(block, fmt.Sprintf("%s.blocks[%d]", path, bi)); err != nil {
				return err
			}
		}
	}
	return checkSerializedSize("presentation", p)
}

// validateBlock checks that a block's content matches its declared type.
func validateBlock(b Block, path string) error {
	clearOthers := func() error {
		switch b.Type {
		case BlockTitle, BlockParagraph:
			if b.Bullets != nil || b.Table != nil {
				return &FieldError{Field: path, Problem: "only the content field matching the type may be set"}
			}
		case BlockBullets:
			if b.Text != "" || b.Table != nil {
				return &FieldError{Field: path, Problem: "only the content field matching the type may be set"}
			}
		case BlockTable:
			if b.Text != "" || b.Bullets != nil {
				return &FieldError{Field: path, Problem: "only the content field matching the type may be set"}
			}
		}
		return nil
	}
	switch b.Type {
	case BlockTitle:
		if err := clearOthers(); err != nil {
			return err
		}
		return checkText(path+".text", b.Text, MaxBlockChars, false)
	case BlockParagraph:
		if err := clearOthers(); err != nil {
			return err
		}
		return checkText(path+".text", b.Text, MaxBlockChars, true)
	case BlockBullets:
		if err := clearOthers(); err != nil {
			return err
		}
		if len(b.Bullets) < 1 || len(b.Bullets) > maxBulletsPerBlock {
			return &FieldError{Field: path + ".bullets", Problem: fmt.Sprintf("must have 1 to %d bullets", maxBulletsPerBlock)}
		}
		for i, bullet := range b.Bullets {
			if err := checkText(fmt.Sprintf("%s.bullets[%d]", path, i), bullet, MaxBlockChars, false); err != nil {
				return err
			}
		}
	case BlockTable:
		if err := clearOthers(); err != nil {
			return err
		}
		if len(b.Table) < 1 || len(b.Table) > maxTableRowsPerBlock {
			return &FieldError{Field: path + ".table", Problem: fmt.Sprintf("must have 1 to %d rows", maxTableRowsPerBlock)}
		}
		for ri, row := range b.Table {
			if len(row) < 1 || len(row) > maxTableColsPerBlock {
				return &FieldError{Field: fmt.Sprintf("%s.table[%d]", path, ri), Problem: fmt.Sprintf("must have 1 to %d columns", maxTableColsPerBlock)}
			}
			for ci, cell := range row {
				if err := checkText(fmt.Sprintf("%s.table[%d][%d]", path, ri, ci), cell, MaxBlockChars, false); err != nil {
					return err
				}
			}
		}
	default:
		return &FieldError{Field: path + ".type", Problem: fmt.Sprintf("unknown block type %q", b.Type)}
	}
	return nil
}

// checkSerializedSize caps the JSON form of a typed input given inline.
func checkSerializedSize(kind string, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return &FieldError{Field: kind, Problem: "could not be serialized"}
	}
	if len(data) > MaxTypedJSONBytes {
		return &FieldError{Field: kind, Problem: fmt.Sprintf("must be at most %d bytes when serialized; stage larger content instead", MaxTypedJSONBytes)}
	}
	return nil
}

// checkText rejects invalid UTF-8, over-limit size, control characters and
// Unicode non-characters. Tab, newline and carriage return are the only
// control characters allowed, and only when allowBreaks is true; every other
// control character — the rest of C0, DEL and the whole C1 range U+0080-U+009F
// — is always rejected, as are non-characters (U+FFFE, U+FFFF and their
// plane variants, where the low 16 bits are all ones).
func checkText(field, value string, maxBytes int, allowBreaks bool) error {
	if !utf8.ValidString(value) {
		return &FieldError{Field: field, Problem: "must be valid UTF-8"}
	}
	if len(value) > maxBytes {
		return &FieldError{Field: field, Problem: fmt.Sprintf("must be at most %d bytes", maxBytes)}
	}
	for _, r := range value {
		isBreak := r == '\t' || r == '\n' || r == '\r'
		if unicode.IsControl(r) && !(isBreak && allowBreaks) {
			return &FieldError{Field: field, Problem: "must not contain control characters"}
		}
		if r&0xFFFE == 0xFFFE {
			return &FieldError{Field: field, Problem: "must not contain Unicode non-characters"}
		}
	}
	return nil
}
