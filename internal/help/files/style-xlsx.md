# XLSX and CSV style guide

Workbook input to XLSX is its native format: **full fidelity**. Typed cells
(`string`, `number`, `boolean`, `date` as `YYYY-MM-DD`) are written as their
types, and formula cells become real formula strings. Sheets are styled in the
theme: the default font, a bold header row on the accent-soft fill with a
frozen pane, thin borders and content-based (capped) column widths.

## Sheet names

At most **31 characters** and none of `: \ / ? * [ ]`; a bad name is a field
error naming the sheet. The rule is checked for every workbook output, not
just XLSX, because a workbook always also produces an XLSX sidecar.

## Workbook limits

10 sheets, 1,000 rows and 50 columns per sheet, 20,000 cells total, 4 KiB per
cell. A presentation table block has at most 50 rows and 50 columns.

## Formulas

Only XLSX output can hold formula cells. Operators `+ - * /` (exactly two
operands) and the functions `SUM`, `MIN`, `MAX`, `COUNT`, `AVERAGE`, over
numbers, cell references (`B2`), ranges (`B2:D4`) and nested expressions;
nesting is capped at 8 deep and 16 operands per formula. CSV, Markdown, text,
PDF, DOCX and PPTX output refuse formula cells with the cell path named.
Falco never computes or caches formula results.

## CSV output

One sheet only: name it with the `sheet` argument when the workbook has
several sheets; Falco never picks silently. Cells render as text: numbers as
written, booleans as `TRUE`/`FALSE`, dates as `YYYY-MM-DD`. Text whose first
non-whitespace character (any Unicode space, not just ASCII space) could
start a spreadsheet formula (`=`, `+`, `-`, `@`,
tab, CR, LF and their full-width forms) gets a visible leading apostrophe. Some
spreadsheet programs remove that apostrophe when saving, so prefer XLSX text
cells for spreadsheet output.

## Theme

`theme: "default"` (accent-soft header fill) or `"plain"` (monochrome).
