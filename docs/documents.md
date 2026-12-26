# Documents

`internal/documents` creates simple documents from bounded, typed input: the
chat agent turns a narrative (Markdown or text), a workbook (typed cells) or a
presentation (typed slides) into a file the user can download. It writes
**Markdown, text, CSV, PDF, DOCX, XLSX and PPTX**; asking for a format that is
not built returns `ErrUnsupported`.

The service is core Go, not a plugin. It never runs, opens or fetches
anything, takes no path, URL or shell input, and writes no file to disk by
itself. **The Library is the only file store**: generated files are saved into
it as agent-added entries (see the chat tool below), and the service keeps no
files of its own. Canonical sources, versions and document editing arrive
with the Library's version-control tools in a later phase.

Every format is rendered from one shared theme (colours, fonts, type scale,
spacing; presets `default` and `plain`), so a report looks like the same
document in PDF, DOCX and PPTX. The rules live in
[the document design language](document-design-language.md); the values live
only in `internal/documents/theme.go`, enforced by a test.

## Chat tool

`document_create` (offered when the Library is available) takes `kind`
(narrative, workbook or presentation) with exactly one matching input, an
`output` (markdown, text, csv, pdf, docx, xlsx or pptx), and optional `title`,
`description`, `sheet` and `theme` (`default` or `plain`; the look every format
shares). It decodes strictly (unknown fields are refused), generates the file
and saves it to the Library as an agent-added entry through the Library's
writer; the bytes decide the stored type.

When a source is converted to a non-text format, the editable source is also
saved alongside as a **sidecar** file paired by name, so it stays editable next
to the derived file: the original Markdown/text for narratives (`report.pdf`
with `report.md`), a native XLSX for workbooks, a native PPTX for presentations.
A generated sidecar (XLSX for workbooks, PPTX for presentations) is rendered in
the same theme as the output; a narrative's sidecar is its original
Markdown/text bytes. The sidecar is saved before the main file, so a sidecar
failure cannot leave a half-written pair; if it ever fails after the main file
was stored, the result reports a partial (mutating) write, never "nothing was
written". Text-format outputs (Markdown, text and CSV) need no sidecar, and an
output in the input's native format (workbook to XLSX, presentation to PPTX) is
the source itself.

The result returns the file ID, name, status, fidelity, projection rule,
warnings, the sidecar's ID and name when one was saved, and a `ref:file/ID`
marker the agent puts alone on a line in its reply, with one short sentence
naming the format and any loss.

Refusals — invalid input, a no-op request, an unsupported format, formula cells
outside XLSX — come back as feedback the model can fix, and nothing is written.

## Line tools

`read_file_lines` returns a 1-based line range of a text file's original
content (text, Markdown and CSV files only; other formats are refused), with
line numbers and the total count. One read returns at most 200 lines
(defaults: start 1, count 50); a range whose text exceeds 24 KiB is refused,
never cut short. `edit_file_lines` applies targeted changes:
each edit is `{"line":N,"text":"..."}` to rewrite line N or
`{"delete_from":N,"delete_to":M}` to delete lines N to M, at most 100 edits,
with line numbers referring to the file as it is now. One rewritten line may
hold at most 4 KiB of text. A line may not be
rewritten twice or both rewritten and deleted, delete ranges may not overlap,
and the result must keep at least one line. Edits follow the Library's
ownership rules: a file the agent added changes at once and is indexed again;
any other file files an approval request holding the proposed text, and
nothing changes until the owner approves.

## Worker file tools

Workers with tools get the same three capabilities as reserved core tools
(`document_create`, `edit_file_lines`, `read_file_lines`), dispatched through
the runner to the application, which enforces the rules above. A worker may
read or edit only files handed to it at spawn or files it created itself.
Workers get no delete tool: deletion stays with the chat agent. See
[runner](runner.md) for the gating and reservation rules.

## Input model

The input is a tagged union with exactly one member:

- `narrative`: `format` is `markdown` or `text`, `content` is non-empty UTF-8
  text (empty or whitespace-only content is refused). The simple default for
  documents, reports and letters. Markdown is full CommonMark plus the GFM
  extensions (parsed with goldmark): headings 1-6, ordered/unordered/nested
  and task lists, block quotes, fenced code blocks, rules, pipe tables with
  alignment colons, and inline bold, italic, code, strikethrough, links and
  autolinks. Links keep only `http`, `https` and `mailto` destinations; any
  other destination (for example `javascript:`, `data:`, `file:`) renders as
  plain text and is counted and named in the result warnings, as are images
  and raw HTML, which are not rendered.
- `workbook`: named sheets of rows of typed cells. Cell types are `string`,
  `number`, `boolean`, `date` (as `YYYY-MM-DD`) and `formula`.
- `presentation`: a title and slides of typed blocks: `title`, `paragraph`,
  `bullets` or `table` (rows of text cells; a table block accepts
  `header: true` to style its first row as a header). Block text accepts the
  same inline Markdown as a narrative.

Only the value field matching a cell's or block's type may be set; anything
else is refused. Unknown fields, invalid UTF-8, control characters (tab,
newline and carriage return are allowed in content; every other control
character, including the C1 range U+0080-U+009F, and Unicode non-characters
such as U+FFFE/U+FFFF are rejected), non-finite numbers, duplicate sheet
names and malformed references are all rejected with a `FieldError` that
names the exact field path and a plain fix. Nothing is trimmed or clipped.

## Formulas

A formula is a restricted syntax tree, never a raw string: the operators
`+ - * /` (exactly two operands) and the functions `SUM`, `MIN`, `MAX`,
`COUNT`, `AVERAGE`, over numbers, cell references (`B2`), ranges (`B2:D4`,
top-left to bottom-right) and nested expressions. Nesting is capped at 8
deep and 16 operands per formula. There are no external references, no
volatile functions, no defined names and no macros. Formula cells are valid
input, but only the XLSX generator can hold them (rendered as formula strings
at generation time, after validation); CSV, Markdown, text and PDF output
refuse them with the cell path named; DOCX and PPTX do not accept workbook
input at all — that refusal names the supported outputs. Falco never computes or caches
formula results.

## Format rules and fidelity

Every result carries a fidelity class and zero or more plain-language
warnings. `full` means nothing was dropped; `projected` means a lossy
projection was used and the result names the rule.

- Requesting a narrative's own format is refused as a no-op (`ErrNoOp`); no
  duplicate is created. A workbook to XLSX or a presentation to PPTX is a
  creation, not a conversion, so it is allowed.
- Narrative to Markdown or text keeps the bytes and warns when the label
  changes the meaning (plain text labelled as Markdown, or Markdown markers
  kept visible as text).
- Narrative to CSV or XLSX: the first Markdown pipe table becomes the rows
  (rule `first-markdown-table`); extra tables and content outside the first
  table are named in warnings. Without a table, each line becomes one row in
  one column (rule `one-row-per-line`). XLSX cells are written as text and
  need no CSV neutralisation.
- Narrative to DOCX: Markdown blocks map to the fixed profile (rule
  `fixed-profile-blocks`); plain text becomes paragraphs. The package carries
  a styles part and a numbering part: headings use real Heading styles (with
  outline levels, so the navigation pane works), lists are real numbered or
  bulleted lists, quotes, code blocks and rules render, tables get borders, a
  repeating header row and weighted column widths, and inline **bold**,
  *italic*, `code`, ~~strike~~ and [links] render as styled runs with true
  hyperlinks (only `http`, `https` and `mailto` destinations). Lists are real
  numbered or bulleted lists over three numbering levels; Markdown list
  nesting is capped at 8 levels and deeper items flatten to the deepest
  level. Images and raw HTML are not rendered, which the warning names.
- Narrative to PPTX: one slide per heading section (rule `heading-sections`);
  plain text becomes a single slide. Slides use the layout's title and body
  placeholders. Inline bold, italic, code and strikethrough render as styled
  runs, links are real hyperlinks (only `http`, `https` and `mailto`
  destinations), bullets are real list bullets (ordered
  lists keep their numbers), and tables become real table objects (up to 10
  columns; wider tables fall back to aligned text lines). The projected deck
  is validated against the presentation limits first.
- Workbook to XLSX: its native format, full fidelity. Typed cells are written
  as their types (dates as ISO text); formula trees become formula strings.
  Sheets are styled in the theme: default font, a bold header row on the
  accent-soft fill with a frozen pane, thin borders and content-based column
  widths. Sheet names must satisfy the format's rules (at most 31 characters,
  no `: \ / ? * [ ]`); they are checked at validation for every workbook
  output, with a field error naming the sheet, because a workbook always also
  produces an XLSX sidecar.
- Workbook to CSV: one sheet. With several sheets the caller must name one
  (`Options.Sheet`); Falco never picks silently. Cells render as text:
  numbers as written, booleans as `TRUE`/`FALSE`, dates as `YYYY-MM-DD`.
- Workbook to Markdown or text: every sheet labelled (`## name` or
  `--- sheet name ---`), rows in order. Cell text is escaped so it cannot
  inject table structure: in Markdown a backslash becomes `\` and a pipe
  becomes `\|`, and line breaks become spaces; in the text projection (rows
  joined with tabs) line breaks and tabs become spaces.
- Presentation to PPTX: its native format, full fidelity.
- Presentation to Markdown or text: slides labelled, blocks in order; tables
  as pipe tables or ` | ` rows. Every block type is supported, so nothing is
  lost.
- Any input to PDF: a paginated A4 report in the theme. A **Markdown
  narrative renders formatted** (rule `markdown-report`): the type scale and
  spacing, headings (which also add outline bookmarks), inline
  bold/italic/code/strikethrough, clickable links (only `http`, `https` and
  `mailto` destinations), bullets with hanging
  indents, quotes, code blocks, rules, and tables as bordered grids with
  content-weighted column widths, a filled bold header row repeated on every
  page, banded rows and plain cells (tables wider than 8 columns render as
  ` | ` text lines instead). Every page has a footer with the document title
  and "Page X of Y". Images and raw HTML are not rendered, which the warning
  names; a plain-text narrative stays a plain full-fidelity report. Workbook
  and presentation inputs become **content-only handouts** (rule
  `content-handout`): every sheet or slide labelled, values and text in
  order, with a visible warning that layout, styling and graphics are not
  rendered. Formula cells are refused. PDFs carry at most 200 pages.
- Formats an input kind does not project to (workbook to DOCX/PPTX,
  presentation to CSV/DOCX/XLSX) are refused with the supported outputs
  named.

## Engines and font

- **Markdown parsing** uses `github.com/yuin/goldmark` pinned at v1.8.8 (MIT)
  with the GFM extensions, so the accepted input is standard Markdown, not a
  private subset. The parser builds an AST that is walked under the input
  limits; images and raw HTML are counted into warnings.
- **PDF** uses `codeberg.org/go-pdf/fpdf` pinned at v0.12.0 (MIT licence) and
  five embedded **DejaVu** font files (`internal/documents/font/`, embedded
  with `go:embed`; about 3.1 MB total in the binary): DejaVu Sans regular,
  bold, oblique and bold-oblique for styled text, and DejaVu Sans Mono for
  code spans. The permissive Bitstream Vera-derived licence is kept at
  `internal/documents/font/LICENSE` as the licence requires. The PDF always
  uses this embedded DejaVu Sans Mono for code spans — its substitute for the
  theme's `Mono` face, which the Office files name (the viewer substitutes
  there). DejaVu covers
  Latin, Greek, Cyrillic, Arabic, Hebrew and many symbols; complex-script
  shaping is limited, and this coverage range is part of the format
  contract. Text is flowed word by word (links, strikethrough lines, hanging
  indents); table cells render as plain text.
- **XLSX** uses `github.com/xuri/excelize/v2` pinned at v2.11.1 (BSD-3-Clause;
  v2.11.1 or later is required for the CVE-2026-107214 fix). Due diligence for
  all dependencies, including transitive licences, is in the plan notes.
- **DOCX and PPTX** use bounded fixed-profile writers on `archive/zip` and
  `encoding/xml` — no dependency. DOCX writes a styles part (document
  defaults, Heading 1-3 with outline levels and keep-with-next, List, Quote,
  Code, Hyperlink), a numbering part (real bullet and decimal lists, three
  levels), tables with explicit borders, a repeating header row, whole rows,
  cell margins and weighted column widths, and hyperlink relationships. PPTX
  writes minimal 16:9 packages (master, layout with title and body
  placeholders, theme, table styles, slides) whose slides use those
  placeholders, with styled runs, real list bullets/auto numbers and real
  `a:tbl` table objects; content that does not fit a slide is refused, never
  shrunk or cut. pptx-go was reviewed and rejected for adoption (pre-1.0,
  minimal adoption).

Generated files have real text layers: the Library's converter extracts them,
so generated PDF, DOCX, XLSX and PPTX files are searchable like uploaded ones
(covered by round-trip tests).

## CSV safety

CSV uses standard quoting. Text cells whose first non-whitespace character
(any Unicode space, not just ASCII space or the ideographic space) could
start a formula in a spreadsheet program — `=`, `+`, `-`, `@`, tab, CR, LF or
their full-width forms — get a visible leading apostrophe. Some spreadsheet
programs remove that apostrophe when the file is saved, so prefer XLSX text
cells for richer spreadsheet output.

## Limits

Fixed constants, checked before generation; a hostile input cannot choose its
own budget:

| Limit | Value |
| --- | --- |
| Inline narrative content | 8 KiB UTF-8 |
| Serialized workbook or presentation (inline) | 12 KiB |
| Workbook | 10 sheets, 1,000 rows/sheet, 50 columns/sheet, 20,000 cells total, 4 KiB/cell |
| Presentation | 50 slides, 50 blocks/slide, 2,000 characters/block |
| Table block | 50 rows, 50 columns |
| Formula | depth 8, 16 operands |
| Markdown list nesting | 8 levels; deeper levels flatten to the cap |
| PDF | 200 pages |
| XLSX sheet name | 31 characters, no `: \ / ? * [ ]` — checked for every workbook (a sidecar XLSX is always produced) |
| PPTX slide content | must fit the 16:9 slide (fit is an estimate from the content); overflow is refused |
| Generated output | 10 MiB |
| Title / description | 255 / 1,000 UTF-8 bytes (the Library's rules) |

Generated bytes are sniffed before being returned: text must be valid UTF-8
with no NUL, CSV must parse back, PDF must start with `%PDF-`, and the Office
formats must be ZIP packages containing their required part (`word/document.xml`,
`xl/workbook.xml`, `ppt/presentation.xml`). Office packages are checked
further: every XML part must be well-formed and every part must have a content
type, so strict consumers accept the file.

## Security rules

- All input is untrusted data, never instructions. Validation happens in Go,
  not only in tool schemas.
- Errors name the field path and a plain fix; their text is safe to show.
- The service takes no executable, URL, path, environment variable or shell
  input, and uses no plugin or adapter.
- Hyperlink destinations from untrusted text are allowlisted to `http`,
  `https` and `mailto`; anything else renders as plain text and is named in
  the result warnings.
- Output files contain no macros, scripts or active content.

## Tests

`go test ./internal/documents` covers normal paths (each input kind with each
output format), exact limits and over-limit refusals, failure paths (invalid
UTF-8, mixed type fields, bad references, over-deep formulas), the CSV
neutralisation and quoting rules, the goldmark parsing (blocks, list variants,
inline spans, warnings), PDF generation (reports, handouts, page cap, footer
and outline), the Office generators (XLSX cells, formulas and styling, DOCX
styles/tables/hyperlinks, PPTX placeholders, real tables and fit refusals,
matrix refusals), the theme (token-only enforcement, WCAG contrast, preset
resolution), the package gates (well-formed parts, content types) and
round-trips of PDF, DOCX, XLSX and PPTX through the Library's converter, the
hyperlink scheme allowlist across PDF/DOCX/PPTX, the list-depth cap and DOCX
numbering validity, control-character and non-character rejection, the CSV
Unicode-space neutralisation, cell-text escaping in the Markdown and text
projections, sheet-name validation, and the sidecar's ordering and theme.
Opening generated files in real applications (Word, PowerPoint, LibreOffice)
remains an owner-run check.
