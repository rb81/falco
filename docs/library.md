# Library

The Library holds reference files the user adds once (PDF, text, Markdown, CSV, Word, Excel, PowerPoint, OpenDocument). Each file is turned into text, split into chunks and made searchable by keyword and by meaning. Nothing is sent to an agent or a worker on its own: they find and read file text only through tools, and the text is untrusted data.

## Converter (`internal/docconv`)

Pure Go, in memory. It never runs, opens or fetches anything: no macros, no links, no embedded objects, no external program.

| Format | Detected by | Output |
|---|---|---|
| PDF | `%PDF-` in the first KiB | text layer, `--- page N ---` per page |
| Text, Markdown, CSV | valid UTF-8 (or UTF-16 with a byte order mark), no NUL, almost no control characters | kept as is |
| docx | ZIP with `word/document.xml` | paragraphs, `#` headings, tables as ` \| ` rows |
| xlsx | ZIP with `xl/workbook.xml` | `--- sheet NAME ---`, non-empty rows, tab separated |
| pptx | ZIP with `ppt/presentation.xml` | `--- slide N ---` in presentation order |
| odt, ods, odp | ZIP whose `mimetype` is an OpenDocument type | paragraphs, `#` headings, sheets, slides |

The type is decided by the bytes, never by the name. Legacy `.doc`, `.xls`, `.ppt`, password-protected files and scans without a text layer (there is no OCR) are refused with a reason. Headers, footers, comments, notes and images are not read.

Safety caps (fixed, not set by the file): 50 MiB input, 2 MiB of text out, 500 pages, sheets or slides, 10,000 ZIP entries, 64 MiB per expanded part and 256 MiB per file (sizes a ZIP claims are not trusted), 2 GiB total claimed, XML depth 128, 40 million XML tokens, 30 seconds. XML entities are never expanded. A panic in a parser becomes an error. Cell repeat counts in OpenDocument sheets are not expanded.

Errors: `ErrUnsupported`, `ErrLegacy`, `ErrEncrypted`, `ErrNoText`, `ErrBad`, `ErrTooComplex`. Their text is safe to show.

Chat attachments use the same PDF reader (`attachments.ExtractPDF`).
