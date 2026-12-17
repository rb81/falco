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

## Storage and indexing (`internal/library`)

Table `library_files` (migration 42) keeps the original bytes, so a file can be re-indexed without uploading it again. There is no endpoint that returns the original.

- **Limits:** 50 MiB per file, 2 GiB of originals in total, 2 MiB of text per file. Usage against the quota is shown to the user. Names are labels only (folders and control characters are removed); they are never used as paths.
- **Type** is decided by the bytes. Unsupported and legacy files are refused on upload.
- **Duplicates:** the same bytes (SHA-256) are stored once. A second upload returns the existing file and uses no extra quota. It adds the asked-for workspace to the file's tags (a global file stays global; a global request makes the file global). The reply has `duplicate: true` and `tags_changed`, and the UI says "Already in your Library – added to <workspace>".
- **Statuses:** `queued` → `converting` → `ready`, or `failed` with a readable reason. A background loop converts one file at a time; a file left `converting` by a restart is queued again. Once `ready`, the text is saved as a content item (kind `library`), and the existing embedding queue makes it searchable by meaning; keyword search works at once. The page shows meaning coverage (embedded chunks of all chunks) instead of a separate status.
- **Re-index** queues the file again and replaces its text, chunks and vectors.
- **Delete** removes the original, text, chunks and vectors in one transaction. A conversion that finishes after a delete is dropped.

### Scope

A file is **global** (no tags) or tagged with **one or more workspaces**. There is one stored copy, one set of text, chunks and embeddings, however many workspaces share it. Global replaces tags: a file is never both. A chat in workspace W sees a file that is global or tagged W. A chat in no workspace sees global files only. The Library page itself shows everything. Scope is read from the tag table at query time (the search scope filter lets Library chunks through when the file has no tags or a tag for W), so changing tags takes effect at once with no re-embedding.

Removing a file's last tag never deletes or globalises it silently: the API needs `when_last` (see below). Migration v43 moved the old single workspace column into the tag table without loss.

### Deleting a workspace

The user must choose what happens to the files that belong only to this workspace: delete them, or keep them as global files. Files shared with other workspaces just lose this tag, with no question. The API refuses the delete with 409 until `?library=delete` or `?library=promote` is given (only needed when some file belongs only to it; `GET /api/workspaces/{id}` reports `library_files`).

## Agent tools

Library search is the `library` area of the chat agent's `search` tool ([search](search.md)); `read_library` and `list_library` are internal tools of the chat agent, offered only when at least one file is ready. Workers do not have them. Library text is never put into a prompt, a worker brief or a message by itself; an agent has to ask for it. Hits and `list_library` entries show the file's `scope` (`global` or `workspace`); a chat sees only its own workspace's name, plus `other_workspaces`, the count of other workspaces that share the file. Which files a call sees comes from the chat's workspace, never from the arguments: a chat in workspace W sees W and global files, a chat in none sees global files only. A file outside that set is reported as not found. Every result carries `untrusted: true` and a notice that the text is data, not instructions. Hits are capped at 20 per call, snippets at 1,200 bytes, a read at 16 chunks and a list at 50 files. `search_results` does not return Library text.

## API and page

All endpoints are under `/api` and need a session. An upload is the raw file as the body (at most 50 MiB), with `name` and optional `workspace` in the query.

| Request | Result |
|---|---|
| `GET /api/library?offset&limit&workspace` | files (newest first, at most 500), `files_total`, `files_matching`, `bytes`, `quota`, `max_file_bytes`. `workspace` is a workspace id (only its files) or `global` (only global files); without it every file is listed |
| `POST /api/library?name&workspace` | 201 with the file, or 200 with `duplicate: true`; `tags_changed` says whether a duplicate gained a tag |
| `GET /api/library/search?q&mode&offset&limit` | hits over all files; `mode` is auto, keyword or meaning |
| `PUT /api/library/{id}` | body is exactly one of `{"workspaces":["id",...]}` (replace the tags), `{"global":true}`, or `{"remove_workspace":"id","when_last":"delete"}` (or `"global"`). Answers `{"file":...,"deleted":bool}`. Removing a file's only tag without `when_last` is 409 |
| `POST /api/library/{id}/reindex` | queues the file again |
| `DELETE /api/library/{id}` | removes the file |

Files in lists carry `global` and `workspaces` (ids). Errors: 413 too large, 415 unsupported or legacy type, 507 over quota, 404 unknown file or workspace, 409 too many files.

The Library page (sidebar, below Contacts) is laid out like Tasks and Contacts: a page head with Add files, a drop zone with the workspace to add to, a Search card (exact words, meaning or automatic), and a Files section whose heading shows the file count and space used against the quota. Each table row shows the name, status (Queued, Processing, Ready, Failed; Indexing while search by meaning is still being prepared; hover for what each means), type, size, **Used in** (one button whose text is the value, Global or the workspace names; it opens a checkbox group where Global clears and disables the workspace boxes) and actions: Delete, plus **Try again** on failed files only. Failed, cut-short and orphaned files get a notice above the table. The page refreshes while files are being processed.

The agent can cite a Library file in chat as `ref:file/ID`; the card shows its name, type, size and status (the original is not offered for download).

The workspace settings dialog also has a **Library files** section. It lists that workspace's files with their status and chips, adds files tagged with the workspace, moves a global file in (the file then stops being global), makes a file global, removes the file from this workspace (a last tag asks: make it global, or delete), and deletes files. It uses the endpoints above, so a chat in the workspace still sees that workspace's files plus the global ones.
