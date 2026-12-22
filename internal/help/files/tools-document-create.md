# document_create guide

Creates one document and saves it to the owner's Library as a file added by
you (global; indexed in the background). The Library is the only file store.

## Call shape

- `kind`: `narrative`, `workbook` or `presentation`, with **exactly one**
  matching input object; a second input member is refused.
- `output`: `markdown`, `text`, `csv`, `pdf`, `docx`, `xlsx` or `pptx`.
- Optional `title` (255 bytes), `description` (1,000), `sheet` (which sheet
  for CSV output) and `theme` (`default` or `plain`).
- Decoding is strict: unknown fields are refused; nothing is trimmed or
  clipped.

## Inputs

- `narrative`: `format` (`markdown` or `text`) and `content` (up to 8 KiB
  UTF-8). Markdown is full CommonMark plus GFM: headings 1-6, ordered,
  unordered, nested and task lists, quotes, fenced code blocks, rules, pipe
  tables with alignment, and inline bold, italic, code, strikethrough, links
  and autolinks. Images and raw HTML are not rendered; they are counted and
  named in `warnings`.
- `workbook`: named `sheets` of rows of typed cells — `string`, `number`,
  `boolean`, `date` (`YYYY-MM-DD`), `formula`. Only the value field matching
  the cell's type may be set. Serialized input at most 12 KiB.
- `presentation`: a `title` and `slides` of typed blocks — `title`,
  `paragraph`, `bullets` or `table` (rows of text cells; `header: true` styles
  the first row as a header). 50 slides, 50 blocks per slide, 2,000
  characters per block. Block text accepts the narrative's inline Markdown.
  Serialized input at most 12 KiB.

## What the result tells you

`file_id`, `name`, `status`, `format`, `fidelity` (`full` or `projected`),
`projection_rule` when lossy, `warnings`, `source_file_id` and
`source_name` when a sidecar was saved, and `marker` — a `ref:file/ID` link
you put alone on one line of your reply, with one short sentence naming the
format and any loss.

## Sidecars

Converting a source to a non-text format also saves the editable source next
to it, paired by name: `report.pdf` with `report.md`, a workbook's native
XLSX, a presentation's native PPTX. Text-format outputs need no sidecar, and
an output in the input's native format (workbook to XLSX, presentation to
PPTX) is the source itself. Asking for a narrative's own format is refused
as a no-op; no duplicate is created.

## Refusals are feedback

Invalid input, a no-op, an unsupported format, formula cells outside XLSX and
impossible projections (workbook to DOCX/PPTX, presentation to CSV/DOCX/
XLSX) come back as errors naming the field path and a plain fix. Nothing is
written, so correct the call and retry.

## Limits

Narrative content 8 KiB; workbook 10 sheets, 1,000 rows and 50 columns per
sheet, 20,000 cells, 4 KiB per cell; presentation 50 slides, 50 blocks per
slide, 2,000 characters per block; formulas 8 deep, 16 operands; PDF 200
pages; generated output 10 MiB. See `help/style-pdf`, `help/style-docx`,
`help/style-pptx` and `help/style-xlsx` for per-format behaviour.
