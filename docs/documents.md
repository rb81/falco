# Documents

`internal/documents` creates simple documents from bounded, typed input: the
chat agent turns a narrative (Markdown or text), a workbook (typed cells) or a
presentation (typed slides) into a file the user can download. This phase
writes **Markdown, text and CSV**. PDF arrives in a later phase, then DOCX,
XLSX and PPTX; asking for a format that is not built yet returns
`ErrUnsupported`.

The service is core Go, not a plugin. It is pure Go and standard library only
in this phase: it never runs, opens or fetches anything, takes no path, URL or
shell input, and writes no file to disk by itself. **The Library is the only
file store**: generated files are saved into it as agent-added entries (see
the chat tool below), and the service keeps no files of its own. Canonical
sources, versions and document editing arrive with the Library's
version-control tools in a later phase.

## Chat tool

`document_create` (chat agent only, offered when the Library is available;
workers get it in a later, opt-in phase) takes `kind` (narrative, workbook or
presentation) with exactly one matching input, an `output` (markdown, text or
csv), and optional `title`, `description` and `sheet`. It decodes strictly
(unknown fields are refused), generates the file and saves it to the Library
as an agent-added entry through the Library's writer; the bytes decide the
stored type. The result returns the file ID, name, status, fidelity,
projection rule, warnings and a `ref:file/ID` marker the agent puts alone on
a line in its reply, with one short sentence naming the format and any loss.
Refusals — invalid input, a no-op request, an unsupported format, formula
cells — come back as feedback the model can fix, and nothing is written.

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
input, but only the XLSX generator (a later phase) can hold them; CSV,
Markdown and text output refuse them with the cell path named.

## Format rules and fidelity

Every result carries a fidelity class and zero or more plain-language
warnings. `full` means nothing was dropped; `projected` means a lossy
projection was used and the result names the rule.

- Requesting the input's own format is refused as a no-op (`ErrNoOp`); no
  duplicate is created.
- Narrative to Markdown or text keeps the bytes and warns when the label
  changes the meaning (plain text labelled as Markdown, or Markdown markers
  kept visible as text).
- Narrative to CSV: the first Markdown pipe table becomes the rows
  (rule `first-markdown-table`); extra tables and content outside the first
  table are named in warnings. Without a table, each line becomes one row in
  one column (rule `one-row-per-line`).
- Workbook to CSV: one sheet. With several sheets the caller must name one
  (`Options.Sheet`); Falco never picks silently. Cells render as text:
  numbers as written, booleans as `TRUE`/`FALSE`, dates as `YYYY-MM-DD`.
- Workbook to Markdown or text: every sheet labelled (`## name` or
  `--- sheet name ---`), rows in order.
- Presentation to Markdown or text: slides labelled, blocks in order; tables
  as pipe tables or ` | ` rows. Every block type is supported, so nothing is
  lost. A presentation does not project to CSV.

## CSV safety

CSV uses standard quoting. Text cells whose first non-space character could
start a formula in a spreadsheet program — `=`, `+`, `-`, `@`, tab, CR, LF or
their full-width forms — get a visible leading apostrophe. Some spreadsheet
programs remove that apostrophe when the file is saved, so prefer XLSX text
cells (a later phase) for richer spreadsheet output.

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
| Generated output | 10 MiB |
| Title / description | 255 / 1,000 UTF-8 bytes (the Library's rules) |

Generated bytes are sniffed before being returned: text must be valid UTF-8
with no NUL, and CSV must parse back.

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
UTF-8, mixed type fields, bad references, over-deep formulas) and the CSV
neutralisation and quoting rules.
