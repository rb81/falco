# PDF style guide

Any input kind can become a PDF: a paginated A4 report in the shared document
theme (see `help/tools-document-create` for the call). PDFs carry at most
**200 pages**.

## What renders from a Markdown narrative (rule `markdown-report`)

- The theme's type scale and spacing; headings also add PDF outline bookmarks
  and keep-with-next, so a heading never sits alone at a page bottom.
- Inline **bold**, *italic*, `code`, ~~strikethrough~~ and [links] as clickable,
  underlined links in the accent colour. Only `http`, `https` and `mailto`
  destinations become links; anything else is plain text and is named in
  `warnings`.
- Bullets with hanging indents, block quotes, fenced code blocks, horizontal
  rules.
- Pipe tables as bordered grids: content-weighted column widths, a filled bold
  header row **repeated on every page**, banded rows, plain text cells.
- Every page has a footer with the document title and "Page X of Y".

## Limits and fallbacks

- Tables wider than **8 columns** render as aligned ` | ` text lines instead
  of a grid.
- Images and raw HTML are never rendered; they are counted and named in the
  result's `warnings`.
- A plain-text narrative stays a plain, full-fidelity report.
- Workbook and presentation inputs become **content-only handouts** (rule
  `content-handout`): every sheet or slide labelled, values and text in order,
  with a visible warning that layout, styling and graphics are not rendered.
  Formula cells are refused for PDF.

## Theme and font

`theme: "default"` (header fills, banded rows) or `"plain"` (monochrome,
bold header over grid lines — printer friendly). The font is the embedded
DejaVu family: Latin, Greek, Cyrillic, Arabic and Hebrew are covered;
complex-script shaping is limited. Code spans always use the embedded DejaVu
Sans Mono — the PDF's substitute for the theme's mono face (`Consolas`),
which the Office files name instead. PDF is not tagged (no PDF/UA), but the
text layer is real and searchable.
