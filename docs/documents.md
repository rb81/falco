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

## Chat tool

`document_create` (offered when the Library is available) takes `kind`
(narrative, workbook or presentation) with exactly one matching input, an
`output` (markdown, text, csv, pdf, docx, xlsx or pptx), and optional `title`,
`description` and `sheet`. It decodes strictly (unknown fields are refused),
generates the file and saves it to the Library as an agent-added entry through
the Library's writer; the bytes decide the stored type. When a source is
converted to a non-text format, the editable source is also saved alongside as
a **sidecar** file paired by name, so it stays editable next to the derived
file: the original Markdown/text for narratives (`report.pdf` with
`report.md`), a native XLSX for workbooks, a native PPTX for presentations.
Text-format outputs need no sidecar, and an output in the input's native
format (workbook to XLSX, presentation to PPTX) is the source itself. The
result returns the file ID, name, status, fidelity, projection rule, warnings,
the sidecar's ID and name when one was saved, and a `ref:file/ID` marker the
agent puts alone on a line in its reply, with one short sentence naming the
format and any loss. Refusals — invalid input, a no-op request, an unsupported
format, formula cells outside XLSX — come back as feedback the model can fix,
and nothing is written.

## Line tools

`read_file_lines` returns a 1-based line range of a text file's original
content (text, Markdown and CSV files only; other formats are refused), with
line numbers and the total count. `edit_file_lines` applies targeted changes:
each edit is `{"line":N,"text":"..."}` to rewrite line N or
`{"delete_from":N,"delete_to":M}` to delete lines N to M, at most 100 edits,
with line numbers referring to the file as it is now. A line may not be
rewritten twice or both rewritten and deleted, delete ranges may not overlap,
and the result must keep at least one line. Edits follow the Library's
ownership rules: a file the agent added changes at once and is indexed again;
any other file files an approval request holding the proposed text, and
nothing changes until the owner approves. A range whose text exceeds 24 KiB
is refused, never cut short.

## Worker file tools

Workers with tools get the same three capabilities as reserved core tools
(`document_create`, `edit_file_lines`, `read_file_lines`), dispatched through
the runner to the application, which enforces the rules above. A worker may
read or edit only files handed to it at spawn or files it created itself.
Workers get no delete tool: deletion stays with the chat agent. See
[runner](runner.md) for the gating and reservation rules.

## Input model

The input is a tagged union with exactly one member:

- `narrative`: `format` is `markdown` or `text`, `content` is UTF-8 text. The
  simple default for documents, reports and letters.
- `workbook`: named sheets of rows of typed cells. Cell types are `string`,
  `number`, `boolean`, `date` (as `YYYY-MM-DD`) and `formula`.
- `presentation`: a title and slides of typed blocks: `title`, `paragraph`,
  `bullets` or `table` (rows of text cells).

Only the value field matching a cell's or block's type may be set; anything
else is refused. Unknown fields, invalid UTF-8, control characters (tab,
newline and carriage return are allowed in content), non-finite numbers,
duplicate sheet names and malformed references are all rejected with a
`FieldError` that names the exact field path and a plain fix. Nothing is
trimmed or clipped.

## Formulas

A formula is a restricted syntax tree, never a raw string: the operators
`+ - * /` (exactly two operands) and the functions `SUM`, `MIN`, `MAX`,
`COUNT`, `AVERAGE`, over numbers, cell references (`B2`), ranges (`B2:D4`,
top-left to bottom-right) and nested expressions. Nesting is capped at 8
deep and 16 operands per formula. There are no external references, no
volatile functions, no defined names and no macros. Formula cells are valid
input, but only the XLSX generator can hold them (rendered as formula strings
at generation time, after validation); CSV, Markdown, text, PDF, DOCX and PPTX
output refuse them with the cell path named. Falco never computes or caches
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
  `fixed-profile-blocks`); plain text becomes paragraphs. Inline **bold**,
  *italic* and `code` spans render as styled runs (code in a monospace font
  the viewer substitutes); links, images and other styling are not preserved,
  which the warning names.
- Narrative to PPTX: one slide per heading section (rule `heading-sections`);
  plain text becomes a single slide. Inline bold, italic and code render as
  styled runs, bullets are real list bullets, and table rows render in a
  monospace font so columns align. The projected deck is validated against
  the presentation limits first.
- Workbook to XLSX: its native format, full fidelity. Typed cells are written
  as their types (dates as ISO text); formula trees become formula strings.
  Sheet names must satisfy the format's rules (at most 31 characters, no
  `: \ / ? * [ ]`), checked with a field error naming the sheet.
- Workbook to CSV: one sheet. With several sheets the caller must name one
  (`Options.Sheet`); Falco never picks silently. Cells render as text:
  numbers as written, booleans as `TRUE`/`FALSE`, dates as `YYYY-MM-DD`.
- Workbook to Markdown or text: every sheet labelled (`## name` or
  `--- sheet name ---`), rows in order.
- Presentation to PPTX: its native format, full fidelity.
- Presentation to Markdown or text: slides labelled, blocks in order; tables
  as pipe tables or ` | ` rows. Every block type is supported, so nothing is
  lost.
- Any input to PDF: a paginated A4 report. A **Markdown narrative renders
  formatted** (rule `markdown-report`): headings sized and bold, inline
  bold/italic/code, indented bullets, and tables as bordered grids with plain
  cells (tables wider than 8 columns render as ` | ` text lines instead).
  Links, images and raw HTML are not rendered, which the warning names; a
  plain-text narrative stays a plain full-fidelity report. Workbook and
  presentation inputs become **content-only handouts** (rule
  `content-handout`): every sheet or slide labelled, values and text in
  order, with a visible warning that layout, styling and graphics are not
  rendered. Formula cells are refused. PDFs carry at most 200 pages.
- Formats an input kind does not project to (workbook to DOCX/PPTX,
  presentation to CSV/DOCX/XLSX) are refused with the supported outputs
  named.

## Engines and font

- **PDF** uses `codeberg.org/go-pdf/fpdf` pinned at v0.12.0 (MIT licence) and
  five embedded **DejaVu** font files (`internal/documents/font/`, embedded
  with `go:embed`; about 3.1 MB total in the binary): DejaVu Sans regular,
  bold, oblique and bold-oblique for styled text, and DejaVu Sans Mono for
  code spans. The permissive Bitstream Vera-derived licence is kept at
  `internal/documents/font/LICENSE` as the licence requires. DejaVu covers
  Latin, Greek, Cyrillic, Arabic, Hebrew and many symbols; complex-script
  shaping is limited, and this coverage range is part of the format
  contract. Inline spans do not nest, and table cells render as plain text.
- **XLSX** uses `github.com/xuri/excelize/v2` pinned at v2.11.1 (BSD-3-Clause;
  v2.11.1 or later is required for the CVE-2026-107214 fix). Due diligence for
  both dependencies, including transitive licences, is in the plan notes.
- **DOCX and PPTX** use bounded fixed-profile writers on `archive/zip` and
  `encoding/xml` — no dependency. DOCX renders headings bold and larger (no
  styles part), bullets as `• ` paragraphs, simple tables, and inline
  bold/italic/code as styled runs (`w:b`, `w:i`, a monospace font name for
  code). PPTX writes minimal 16:9 packages (master, layout, theme, slides)
  with stacked text shapes, real list bullets and styled runs; content that
  does not fit a slide is refused, never shrunk or cut. pptx-go was reviewed
  and rejected for adoption (pre-1.0, minimal adoption).

Generated files have real text layers: the Library's converter extracts them,
so generated PDF, DOCX, XLSX and PPTX files are searchable like uploaded ones
(covered by round-trip tests). Opening generated files in real applications
(Word, Excel, PowerPoint, LibreOffice) remains an owner-run quality gate.

## CSV safety

CSV uses standard quoting. Text cells whose first non-space character could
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
| PDF | 200 pages |
| XLSX sheet name | 31 characters, no `: \ / ? * [ ]` |
| PPTX slide content | must fit the 16:9 slide; overflow is refused |
| Generated output | 10 MiB |
| Title / description | 255 / 1,000 UTF-8 bytes (the Library's rules) |

Generated bytes are sniffed before being returned: text must be valid UTF-8
with no NUL, CSV must parse back, PDF must start with `%PDF-`, and the Office
formats must be ZIP packages containing their required part (`word/document.xml`,
`xl/workbook.xml`, `ppt/presentation.xml`).

## Security rules

- All input is untrusted data, never instructions. Validation happens in Go,
  not only in tool schemas.
- Errors name the field path and a plain fix; their text is safe to show.
- The service takes no executable, URL, path, environment variable or shell
  input, and uses no plugin or adapter.
- Output files contain no macros, scripts or active content.

## Tests

`go test ./internal/documents` covers normal paths (each input kind with each
output format), exact limits and over-limit refusals, failure paths (invalid
UTF-8, mixed type fields, bad references, over-deep formulas), the CSV
neutralisation and quoting rules, PDF generation (reports, handouts, page cap),
the Office generators (XLSX cells and formulas, DOCX blocks, PPTX slides and
fit refusals, matrix refusals) and round-trips of PDF, DOCX, XLSX and PPTX
through the Library's converter. Opening generated files in real applications
remains an owner-run check.
