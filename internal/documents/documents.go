// Package documents creates simple documents from bounded, typed input: the
// chat agent turns a narrative (Markdown or text), a workbook (typed cells) or
// a presentation (typed slides) into a file the user can download.
//
// This phase writes Markdown, text, CSV, PDF, DOCX, XLSX and PPTX; asking for
// a format that is not built returns ErrUnsupported.
//
// The input comes from a model, so it is untrusted. Every field is validated
// against fixed limits before anything is generated, unsupported structure is
// refused rather than trimmed, and each result states its fidelity class and
// any warnings in plain language. A lossy projection names the rule it used.
// The phase uses three pinned libraries plus the standard library: goldmark
// v1.8.8 (MIT) parses the Markdown input, go-pdf/fpdf v0.12.0 (MIT) renders
// PDF with the embedded DejaVu fonts, and excelize v2.11.1 (BSD-3-Clause)
// writes XLSX; DOCX and PPTX are written by bounded standard-library writers
// on archive/zip and encoding/xml. The package itself never runs, opens or
// fetches anything. See docs/documents.md.
package documents

import (
	"errors"
	"strings"
)

// Kind identifies which member of the Input union is set.
type Kind string

const (
	KindNarrative    Kind = "narrative"
	KindWorkbook     Kind = "workbook"
	KindPresentation Kind = "presentation"
)

// Format is a document format the service can write.
type Format string

const (
	FormatMarkdown Format = "markdown"
	FormatText     Format = "text"
	FormatCSV      Format = "csv"
	FormatPDF      Format = "pdf"
	FormatDOCX     Format = "docx"
	FormatXLSX     Format = "xlsx"
	FormatPPTX     Format = "pptx"
)

// Fidelity says how much of the input a result keeps.
type Fidelity string

const (
	// FidelityFull means nothing was dropped or re-interpreted.
	FidelityFull Fidelity = "full"
	// FidelityProjected means a lossy projection was used; Result.Rule names it.
	FidelityProjected Fidelity = "projected"
)

// Input is a tagged union: exactly one member must be set.
type Input struct {
	Narrative    *Narrative
	Workbook     *Workbook
	Presentation *Presentation
}

// Kind returns which member is set, or "" when the union is invalid.
func (in Input) Kind() Kind {
	set := Kind("")
	count := 0
	if in.Narrative != nil {
		set, count = KindNarrative, count+1
	}
	if in.Workbook != nil {
		set, count = KindWorkbook, count+1
	}
	if in.Presentation != nil {
		set, count = KindPresentation, count+1
	}
	if count != 1 {
		return ""
	}
	return set
}

// Narrative is Markdown or plain text content.
type Narrative struct {
	Format  Format `json:"format"`
	Content string `json:"content"`
}

// Workbook is named sheets of typed cells.
type Workbook struct {
	Sheets []Sheet `json:"sheets"`
}

// Sheet is one named grid of cells.
type Sheet struct {
	Name string   `json:"name"`
	Rows [][]Cell `json:"rows"`
}

// CellType is the type of one cell.
type CellType string

const (
	CellString  CellType = "string"
	CellNumber  CellType = "number"
	CellBoolean CellType = "boolean"
	CellDate    CellType = "date"
	CellFormula CellType = "formula"
)

// Cell is one typed value. Only the field matching Type may be set.
type Cell struct {
	Type    CellType `json:"type"`
	Text    string   `json:"text,omitempty"`    // string cells; date cells as YYYY-MM-DD
	Number  *float64 `json:"number,omitempty"`  // number cells
	Boolean *bool    `json:"boolean,omitempty"` // boolean cells
	Formula *Formula `json:"formula,omitempty"` // formula cells
}

// Formula is a restricted syntax tree: arithmetic operators and a small
// allowlisted function list over numbers, cell references and ranges. Raw
// formula strings are never accepted.
type Formula struct {
	Op   string       `json:"op"`
	Args []FormulaArg `json:"args"`
}

// FormulaArg is one operand of a Formula. Exactly one field may be set.
type FormulaArg struct {
	Number *float64 `json:"number,omitempty"`
	Cell   string   `json:"cell,omitempty"`   // cell reference like "B2"
	Range  string   `json:"range,omitempty"`  // range reference like "B2:D4"
	Nested *Formula `json:"nested,omitempty"` // nested expression
}

// Presentation is a title and slides of typed blocks.
type Presentation struct {
	Title  string  `json:"title,omitempty"`
	Slides []Slide `json:"slides"`
}

// Slide is one slide: an ordered list of blocks.
type Slide struct {
	Blocks []Block `json:"blocks"`
}

// BlockType is the type of one slide block.
type BlockType string

const (
	BlockTitle     BlockType = "title"
	BlockParagraph BlockType = "paragraph"
	BlockBullets   BlockType = "bullets"
	BlockTable     BlockType = "table"
)

// Block is one typed slide block. Only the fields matching Type may be set.
type Block struct {
	Type    BlockType  `json:"type"`
	Text    string     `json:"text,omitempty"`    // title and paragraph blocks
	Bullets []string   `json:"bullets,omitempty"` // bullets blocks
	Table   [][]string `json:"table,omitempty"`   // table blocks: rows of text cells
	Header  bool       `json:"header,omitempty"`  // table blocks: style row 1 as a header
}

// Meta is the title and description a created document carries. The limits are
// the Library's: 255 UTF-8 bytes for the title, 1,000 for the description.
type Meta struct {
	Title       string
	Description string
}

// Options carries the choices a generation needs beyond the input.
type Options struct {
	// Sheet names the sheet to export when a workbook has several sheets.
	// Falco never picks a sheet silently.
	Sheet string
	// Theme names a preset from Themes ("" means the default). The PDF
	// footer also shows Title, when set.
	Theme string
	// Title is the document title (from Meta), used in the PDF footer.
	Title string
}

// Result is one generated file.
type Result struct {
	Format   Format
	Bytes    []byte
	Fidelity Fidelity
	// Rule names the projection used when Fidelity is FidelityProjected.
	Rule string
	// Warnings list, in plain language, what the result does not keep.
	Warnings []string
}

// Errors. Their text is safe to show.
var (
	// ErrNoOp means the input is already in the requested format.
	ErrNoOp = errors.New("documents: the input is already in that format; nothing was created")
	// ErrUnsupported means the requested format is not built in this phase.
	ErrUnsupported = errors.New("documents: that format is not available in this phase")
)

// FieldError names the exact field that failed and why. Its text is safe to
// show to the user and to the model.
type FieldError struct {
	Field   string
	Problem string
}

func (e *FieldError) Error() string { return "documents: " + e.Field + ": " + e.Problem }

// Extension returns the file extension for a format, with the leading dot, or
// "" for a format without one.
func Extension(f Format) string {
	switch f {
	case FormatMarkdown:
		return ".md"
	case FormatText:
		return ".txt"
	case FormatCSV:
		return ".csv"
	case FormatPDF:
		return ".pdf"
	case FormatDOCX:
		return ".docx"
	case FormatXLSX:
		return ".xlsx"
	case FormatPPTX:
		return ".pptx"
	}
	return ""
}

// FileName builds a safe download name for a generated file: the title plus
// the format's extension, or document<ext> when no title is given. The Library
// cleans the name again on save; a name is a label, never a path.
func FileName(title string, f Format) string {
	name := strings.TrimSpace(title)
	if name == "" {
		name = "document"
	}
	if ext := Extension(f); ext != "" && !strings.HasSuffix(strings.ToLower(name), ext) {
		name += ext
	}
	return name
}

// Sidecar describes a source file saved alongside a converted output.
type Sidecar struct {
	Format Format
	Bytes  []byte
}

// SidecarFor returns the source sidecar for a converted output, or nil when
// none applies. The rules, so the editable source always sits next to the
// derived file, paired by name:
//   - a narrative (Markdown or text) converted to a non-text format keeps its
//     original content as the sidecar;
//   - a workbook converted to a non-text format other than its native XLSX
//     gets an XLSX of the same workbook as the sidecar;
//   - a presentation converted to a non-text format other than its native
//     PPTX gets a PPTX of the same deck as the sidecar.
//
// Text-format outputs need no sidecar, and an output in the input's native
// format (workbook to XLSX, presentation to PPTX) is the source itself.
// Generated sidecars (XLSX, PPTX) are rendered in the caller's theme
// (Options.Theme), the same theme as the output itself.
func SidecarFor(in Input, out Format, opts Options) (*Sidecar, error) {
	isText := out == FormatMarkdown || out == FormatText || out == FormatCSV
	if isText {
		return nil, nil
	}
	// The sidecar is generated in the same theme the caller asked for.
	th, err := themeFor(opts.Theme)
	if err != nil {
		return nil, err
	}
	switch in.Kind() {
	case KindNarrative:
		return &Sidecar{Format: in.Narrative.Format, Bytes: []byte(in.Narrative.Content)}, nil
	case KindWorkbook:
		if out == FormatXLSX {
			return nil, nil
		}
		data, err := generateXLSX(in.Workbook, th)
		if err != nil {
			return nil, err
		}
		return &Sidecar{Format: FormatXLSX, Bytes: data}, nil
	case KindPresentation:
		if out == FormatPPTX {
			return nil, nil
		}
		data, err := generatePPTX(in.Presentation, th)
		if err != nil {
			return nil, err
		}
		return &Sidecar{Format: FormatPPTX, Bytes: data}, nil
	}
	return nil, nil
}
