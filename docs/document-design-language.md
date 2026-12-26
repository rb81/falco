# Document design language

The rules every generated document (PDF, DOCX, PPTX, XLSX) follows. The look
lives in exactly one place — the `Theme` values in `internal/documents/theme.go`
— and every generator reads its colours and sizes from there. The PDF's font
families are fixed constants (`pdf.go`, the embedded DejaVu files), exempt from
the test; only the Office files name the theme's `Sans`/`Mono`.
`theme_test.go` fails `go test` if any non-test file other than `theme.go` uses
a raw colour or one of the known font names, the same way
`internal/web/design_test.go` keeps the web UI on its tokens. Change the look
in `theme.go` (or add a preset there), change this document.

## Identity

The same calm, precise, light identity as the web interface
([design language](design-language.md): neutral greys, near-black ink, one
blue accent for links, hairline structure. Documents are print-first: white
paper, no dark variant, no decoration.

| Role | Theme field | Used for |
| --- | --- | --- |
| Paper | `Paper` | page and slide background |
| Ink | `Ink` | body text, headings |
| Muted | `Muted` | PDF footer, block quotes |
| Accent | `Accent` | links (and underline), nothing else |
| Accent soft | `AccentSoft` | table header fill (when `TableHeaderFill`) |
| Zebra | `Zebra` | banded table rows (`""` for none) |
| Border | `Border` | table grid lines, horizontal rules (3:1 on paper) |

## Type

One sans family (`Sans`, DejaVu Sans — embedded in the PDF, named in the
Office files where the viewer substitutes) and one mono (`Mono`) for code.
The PDF substitutes its embedded DejaVu Sans Mono for the theme's mono face
(the only mono font embedded); the Office files name `Mono` (Consolas) and
the viewer substitutes there.

Document scale, in points, one job each: `H1` 20, `H2` 15, `H3` 12, `Body` 10,
`Small` 9 (tables, handout rows), `Footer` 8. Headings 4-6 render at `H3`.
Deck scale: `SlideTitle` 28 (all titles, deck title included), `SlideBody` 18,
`SlideSmall` 12 (slide tables). (`Theme.DeckTitle` 32 is defined but unused.)

Weights: 400 text, bold only for headings, the table header row and emphasis.

## Spacing

In the paginated formats (PDF, DOCX), leading is `LineFactor` (1.4) times the
font size. Paragraphs get
`ParaAfterFactor` (0.5) of a line after them; headings get
`HeadBeforeFactor` (1.2) of their own line before and `HeadAfterFactor` (0.4)
after, and never sit at the bottom of a page alone (keep-with-next). PPTX uses
fixed spacing (1.2 line height, 6 pt after paragraphs); content that overflows
a slide is refused, never shrunk. Bullets
hang: wrapped lines indent past the marker. Tables pad cells and never split
a row across a page.

## Structure rules per format

- Zebra banding uses the same phase in every format that bands (PDF, DOCX,
  PPTX): rows at even positions in the table (the header row counts as row 0)
  get the `Zebra` fill, so a table looks the same across formats.
- **DOCX** carries a styles part (document defaults plus Heading 1-3 with
  outline levels, List, Quote, Code, Hyperlink) and a numbering part, so
  headings appear in the navigation pane and lists are real lists. Tables
  have explicit borders, a repeating header row (`tblHeader`), whole rows
  (`cantSplit`), cell margins and content-weighted column widths. Links are
  real hyperlinks.
- **PPTX** slides use the layout's title and body placeholders (Outline view
  and screen readers work). Tables are real `a:tbl` objects up to 10 columns
  (content-weighted grid, filled bold header, banded rows, thin borders);
  wider tables fall back to aligned text lines. Links are real hyperlinks.
- **PDF** is a paginated A4 report: the type scale and spacing above, a footer
  with the document title and "Page X of Y", outline bookmarks for headings,
  clickable links, and tables with a header row repeated on every page.
  Tables wider than 8 columns render as text lines.
- **XLSX** sheets use the theme font, a styled frozen header row, thin
  borders around the used range and content-based column widths (capped).

## Presets

`document_create` takes an optional `theme`: `default` (header fills, banded
rows) or `plain` (monochrome, bold header over grid lines — printer friendly).
The model picks a name, never a colour; unknown names are refused.

## Accessibility

Text colours keep 4.5:1 on paper (checked by `theme_test.go`), grid lines
3:1. Headings are real heading styles/placeholders, lists are real lists,
table header rows are marked, and links are underlined as well as coloured.
PDF is not tagged (no pure-Go engine we accept does PDF/UA); the text layer
is real and searchable.
