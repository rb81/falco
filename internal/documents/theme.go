// This file is the one place a generated document's look is defined: the
// document theme. Every generator (PDF, DOCX, PPTX, XLSX) reads its colours,
// fonts, type sizes and spacing from a Theme value, never from raw literals,
// so all formats share one design language (docs/document-design-language.md).
// theme_test.go enforces that rule: no hex colour or font name may appear in
// any other file of this package.
//
// Colours are hex strings without the '#'. The palette mirrors the web design
// language's light scheme (docs/design-language.md): near-black ink, one blue
// accent for links, hairline lines, and a 3:1 border grey for table grids.
package documents

import (
	"fmt"
	"strconv"
	"strings"
)

// Theme is the fixed look of one generated document. Sizes are in points;
// Office generators convert them (DOCX half-points, PPTX hundredths of a
// point). Fills may be "" for none (the plain preset).
type Theme struct {
	Name string

	// Fonts. Sans is named in the Office files (the viewer substitutes when
	// absent) and embedded in the PDF; Mono is the code font, likewise.
	Sans string
	Mono string

	// Colour roles, as hex without '#'.
	Paper      string // page/slide background
	Ink        string // body and heading text
	Muted      string // footer, meta text
	Accent     string // links
	AccentSoft string // table header fill
	Zebra      string // banded table rows ("" for none)
	Border     string // table grid lines and horizontal rules (3:1 on paper)

	// Document type scale in points.
	H1, H2, H3 float64
	Body       float64
	Small      float64 // tables, handout rows, PDF footer is Small-1
	Footer     float64

	// Deck type scale in points.
	DeckTitle   float64
	SlideTitle  float64
	SlideBody   float64
	SlideSmall  float64 // slide tables

	// Spacing, as factors of the line height (size * LineFactor).
	LineFactor       float64 // leading inside a paragraph
	ParaAfterFactor  float64 // gap after a paragraph
	HeadBeforeFactor float64 // gap before a heading
	HeadAfterFactor  float64 // gap after a heading

	// TableHeaderFill, when false, renders the header row bold with no fill.
	TableHeaderFill bool
}

// Themes holds the named presets document_create may ask for. The model picks
// a name, never a colour.
var Themes = map[string]Theme{
	"default": {
		Name: "default", Sans: "DejaVu Sans", Mono: "Consolas",
		Paper: "FFFFFF", Ink: "17171C", Muted: "5B5B66", Accent: "3452D9", AccentSoft: "ECEFFF",
		Zebra: "F7F7F9", Border: "85858F",
		H1: 20, H2: 15, H3: 12, Body: 10, Small: 9, Footer: 8,
		DeckTitle: 32, SlideTitle: 28, SlideBody: 18, SlideSmall: 12,
		LineFactor: 1.4, ParaAfterFactor: 0.5, HeadBeforeFactor: 1.2, HeadAfterFactor: 0.4,
		TableHeaderFill: true,
	},
	"plain": {
		// Printer-friendly monochrome: bold header row, grid lines, no fills.
		Name: "plain", Sans: "DejaVu Sans", Mono: "Consolas",
		Paper: "FFFFFF", Ink: "17171C", Muted: "5B5B66", Accent: "3452D9", AccentSoft: "",
		Zebra: "", Border: "85858F",
		H1: 20, H2: 15, H3: 12, Body: 10, Small: 9, Footer: 8,
		DeckTitle: 32, SlideTitle: 28, SlideBody: 18, SlideSmall: 12,
		LineFactor: 1.4, ParaAfterFactor: 0.5, HeadBeforeFactor: 1.2, HeadAfterFactor: 0.4,
		TableHeaderFill: false,
	},
}

// DefaultThemeName is the preset used when the caller names none.
const DefaultThemeName = "default"

// themeFor resolves the requested preset name ("" means the default) to a
// Theme. An unknown name is refused with a field error naming the choices.
func themeFor(name string) (Theme, error) {
	if name == "" {
		name = DefaultThemeName
	}
	th, ok := Themes[name]
	if !ok {
		names := make([]string, 0, len(Themes))
		for n := range Themes {
			names = append(names, strconv.Quote(n))
		}
		return Theme{}, &FieldError{Field: "theme", Problem: fmt.Sprintf("unknown theme %q; choose one of %s", name, strings.Join(names, ", "))}
	}
	return th, nil
}

// rgb255 splits a theme hex colour into fpdf's 0-255 components.
func rgb255(hex string) (r, g, b int) {
	v, err := strconv.ParseUint(hex, 16, 32)
	if err != nil || len(hex) != 6 {
		return 0, 0, 0
	}
	return int(v >> 16 & 0xff), int(v >> 8 & 0xff), int(v & 0xff)
}
