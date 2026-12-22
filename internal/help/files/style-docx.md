# DOCX style guide

A Markdown narrative becomes a .docx through a fixed block profile (rule
`fixed-profile-blocks`); plain text becomes paragraphs. Workbook and
presentation inputs have no DOCX projection and are refused, with the
supported outputs named.

## The block profile

- The package carries a **styles part** (document defaults plus Heading 1-3
  with outline levels and keep-with-next, List, Quote, Code, Hyperlink) and a
  **numbering part** (real bullet and decimal lists, three levels), so headings
  appear in the navigation pane and lists are real lists. Markdown list nesting
  is capped at 8 levels; deeper items flatten to the deepest numbering level.
- Block quotes, fenced code blocks and horizontal rules render.
- Tables get explicit borders, a **repeating header row** (`tblHeader`), whole
  rows (`cantSplit`), cell margins and content-weighted column widths.
- Inline **bold**, *italic*, `code`, ~~strike~~ and [links] render as styled
  runs; links are true hyperlinks, but only `http`, `https` and `mailto`
  destinations — anything else is plain text and named in `warnings`.

## Not rendered

- Images and raw HTML are not rendered; the result's `warnings` name them.
- Unlike PDF and PPTX there is no column cap: column widths are weighted by
  content.

## Theme

`theme: "default"` or `"plain"`. The same theme drives PDF, XLSX and PPTX, so
a report looks like the same document in every format. The font is DejaVu
Sans, named in the file where the viewer substitutes it.
