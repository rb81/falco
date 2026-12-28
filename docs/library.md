# Library

The Library holds reference files the user adds once (PDF, text, Markdown, CSV, Word, Excel, PowerPoint, OpenDocument) and media kept for its bytes (images and audio on the artifact allow-list). Document files are turned into text, split into chunks and made searchable by keyword and by meaning; media has no text, is stored ready at once and is kept for viewing and download. Files are not sent to an agent or worker by default: chats can find and read them through tools, and a workspace can explicitly select references or full text for its chats (media files: references only, they have no text). Workspace file text is untrusted data; workers never receive it automatically. Nothing enters the Library automatically: a file arrives only when the user uploads or saves it, or the agent saves it with its tools.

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

Safety caps (fixed, not set by the file):

- 50 MiB input, 2 MiB of text out, 500 pages, sheets or slides.
- 10,000 ZIP entries, 64 MiB per expanded part and 256 MiB per file (sizes a
  ZIP claims are not trusted), 2 GiB total claimed.
- XML depth 128, 40 million XML tokens, 1,000,000 shared-string entries and
  16 MiB of shared strings per spreadsheet.
- 30 seconds.

XML entities are never expanded. A panic in a parser becomes an error. Cell repeat counts in OpenDocument sheets are not expanded. At most 4 files are parsed at once: a parser stuck inside the third-party PDF reader cannot be interrupted mid-call and keeps its slot past the 30-second limit, so a few hostile files can delay later conversions until they finish or Falco restarts, but such parsers cannot accumulate without bound.

Errors: `ErrUnsupported`, `ErrLegacy`, `ErrEncrypted`, `ErrNoText`, `ErrBad`, `ErrTooComplex`. Their text is safe to show.

Chat attachments use the same PDF reader (`attachments.ExtractPDF`).

## Storage and indexing (`internal/library`)

Table `library_files` (migration 42) keeps the original bytes, so a file can be re-indexed, viewed or downloaded without uploading it again.

- **Limits:** 50 MiB per file, 2 GiB of originals in total, 2 MiB of text per
  file, 10,000 files, 200 workspace tags per file. Usage against the quota is shown to the user. Names are labels only (folders and control characters are removed); they are never used as paths.
- Stored originals are checked against their recorded size and SHA-256 digest before download, conversion or duplicate reuse. A mismatch fails rather than serving or indexing the damaged bytes.
- **Type** is decided by the bytes. Unsupported and legacy files are refused on upload. Images and audio on the artifact allow-list (see [artifacts](artifacts.md)) are accepted as **media**: they have no text to extract, so they are stored `ready` at once with their sniffed MIME type as the format, are never queued for conversion, are not searchable, and `read_library` answers that they have no text. Re-indexing a media file changes nothing. Their original bytes can be viewed inline (`?view=1`, checked against the bytes again) or downloaded like any other file.
- **Preview** uses **Play** for audio and **View** for images, PDFs and text.
  Files without an inline preview still offer **Download**.
- **Duplicates:** the same bytes (SHA-256) are stored once. A second upload returns the existing file and uses no extra quota. An explicit workspace upload adds that workspace unless the file is already global; an explicit global upload makes the file global. The reply has `duplicate: true` and `tags_changed`. When a workspace upload finds an existing global file, the UI says it remains global and no workspace link or context mode was added. **Save to Library** from a chat instead keeps all existing workspace links and their context modes. It marks the file as the user's even if the agent originally added it. A new chat save is global.
- **Statuses:** `queued` → `converting` → `ready`, or `failed` with a readable reason. A background loop converts one file at a time; a file left `converting` by a restart is queued again. Once `ready`, the text is saved as a content item (kind `library`), and the existing embedding queue makes it searchable by meaning; keyword search works at once. The page shows meaning coverage (embedded chunks of all chunks) instead of a separate status.
- **Re-index** queues the file again and replaces its text, chunks and vectors.
- **Delete** removes the original, text, chunks and vectors in one transaction. A conversion that finishes after a delete is dropped.

### Scope

A file is **global** (no tags) or tagged with **one or more workspaces**. There is one stored copy, one set of text, chunks and embeddings, however many workspaces share it. Global replaces tags: a file is never both. Chats and the Library page can find and read all files regardless of tags.

Removing a file's last tag never deletes or globalises it silently: the API needs `when_last` (see below). Migration v43 moved the old single workspace column into the tag table without loss.

Each workspace/file link has its own context mode: **Reference** (the default)
or **Full text**. Reference mode adds a short file reference to chats in that
workspace; the chat agent can use the existing Library tools to find and read
the file. Full text adds the complete extracted text to those chats as labelled
untrusted data. Existing links migrate to Reference. A link shared by several
workspaces can use a different mode in each one. Media files (images and audio)
have no text to extract, so their links are reference-only: the mode setter
refuses Full text for them, the API answers 400 with a clear error, the
workspace settings page never offers the option, and the runtime read keeps
failing with the no-text error as a backstop for a link saved before the
refusal. Unlinking a file or deleting its workspace removes that link's mode.
Deleting the file removes all its links and modes.

Full text is included only after conversion succeeds and only when extraction
retained the complete text. Missing text, queued or converting files, failed
conversion and truncated text return an explicit error before the model call;
the system does not substitute a reference or shorten selected text. If the
combined prompt context exceeds the configured budget, the chat turn fails
before the model call. Re-indexing keeps the selected mode but pauses full-text
context until the replacement extraction is ready. Library context is added
only to chats in the selected workspace and is never handed to workers
automatically.

### Deleting a workspace

Deleting a workspace keeps its files and removes its tag. Files with no remaining tags become global.

## Agent tools

Library search is the `library` area of the chat agent's `search` tool ([search](search.md)); `read_library` and `list_library` are internal tools of the chat agent, offered only when at least one file is ready. Workers do not have them; a worker reads only the files the agent hands it (below). Other than workspace files explicitly set to Full text, Library text is not put into a prompt, a worker brief or a message by itself; an agent has to ask for it. Chats can search, list and read all files, including those tagged with other workspaces. Every result carries `untrusted: true` and a notice that the text is data, not instructions. Hits are capped at 20 per call, snippets at 1,200 bytes, a read at 16 chunks and a list at 50 files. `search_results` does not return Library text. When sending a Library original by email, the chat agent can give a worker the file ID to attach by reference; the worker does not need its contents.

### Handing files to workers

`spawn` takes `library_files`: Library file IDs (at most 8, counted together with `attachments`). The files are passed by reference, not copied. The spawn is refused if a file is unknown or not `ready`, or if the profile is one-shot. The worker's instructions list each file with a `result_id` of `library:<file id>`, and the worker reads it with its `read_result` tool (parts, `start` to continue). A worker can read only the Library files it was given; any other `library:` id is refused. The text is current when read, so a later edit shows up, and a deleted file stops resolving.

### Writing, editing and deleting (agent)

The chat agent can also change the Library, with four more internal tools
(offered whenever there is a Library; workers do not have them). It changes
files it added freely; for a file the user added, it can only file a request
that waits for the user's approval.

Generated documents (`document_create`, see [documents](documents.md)) are
saved through the same agent-authored path in any converter-supported format:
the bytes decide the type, a duplicate keeps the author it already has, and a
narrative converted to PDF keeps its original source as a name-paired sidecar
file.

Two line tools work on text files (text, Markdown, CSV): `read_file_lines`
returns a 1-based line range of the original content, and `edit_file_lines`
applies targeted line rewrites and deletions with the same ownership rules
(agent-added files change at once; other files wait for approval; edits in one
call all refer to the file as it is before the call; separate calls are
serialized, each on the result of the previous one). Workers get the same
document and line capabilities as reserved core tools, gated to files handed to
them or files they created themselves — a duplicate (the same bytes already in
the Library) keeps the author it already has and is not handed to the worker —
but no delete tool (see [runner](runner.md)).

- `write_library` (`name`, `content`) adds a text or Markdown file (up to 30,000 characters per call; a name with no extension gets `.md`). It is global and marked **Added by agent** in the table. If the same bytes already exist, nothing is added and the existing file keeps its author. A file the user uploads with the same bytes as an agent file becomes the user's.
- `save_artifact` (`artifact_id`, optional `name`) copies a generated image or audio file into the Library, marked as the agent's, so the media survives the chat it was made in. Only an artifact of a worker started from the same chat can be saved (the rule the chat view uses to show media markers); any other id is refused as feedback. The name defaults to the artifact's description, then to its download name. Nothing is saved automatically — media shown in a chat dies with the chat unless the agent saves it here or the user saves it from the chat view (below).
- `edit_library` (`file_id`, `content`, optional `name`) replaces the whole text of a file, then indexes it again; the old text stays searchable until the new text is ready. For a file the agent added this happens at once. For any other file it files an **edit request** and the file stays unchanged; a newer edit request for the same file replaces the waiting one.
- `delete_library` (`file_id`) deletes a file the agent added at once. For any other file it files a **deletion request** and the file stays.

Requests appear in the approval dialog (and as a count on the Library link). A deletion offers **Delete the file** or **Keep the file**; an edit shows the start of the proposed text and offers **Apply the edit** (the file keeps its author) or **Keep the file as it is**. A request whose file is already gone is closed on its own. At most 50 waiting requests, and an edit request holds at most 1 MiB of proposed text — a larger proposal is refused whole, never truncated — so waiting requests stay a small, fixed budget next to the 2 GiB quota.

Who added a file is stored in `library_files.author` (`user` or `agent`; schema v72); requests (`kind` delete or edit, with the proposed name and text for an edit; schema v73) are in `library_delete_requests`.

## API and page

All endpoints are under `/api` and need a session. An upload is the raw file as the body (at most 50 MiB), with `name` and optional `workspace` in the query.

| Request | Result |
|---|---|
| `GET /api/library?offset&limit&workspace` | files (newest first, at most 500), `files_total`, `files_matching`, `bytes`, `quota`, `max_file_bytes`. `workspace` is a workspace id (only its files) or `global` (only global files); without it every file is listed |
| `GET /api/library-deletions?status` | requests the agent made (`requests`: `id`, `kind` (`delete` or `edit`), `file_id`, `file_name`, `new_name` and `preview` for an edit, `summary`, `status`, `created_at`); `POST …/{id}/approve` deletes the file or applies the edit, `…/{id}/reject` leaves the file as it is. `/api/status` `review.library_deletes` counts the pending ones |
| `POST /api/library?name&workspace` | 201 with the file, or 200 with `duplicate: true`; `tags_changed` says whether a duplicate gained a workspace link or became global |
| `GET /api/library/search?q&mode&offset&limit` | hits over all files; `mode` is auto, keyword, meaning or hybrid |
| `GET /api/library/{id}/content` | downloads the original; `?view=1` previews PDF, text and media files inline (media only when its bytes sniff as the stored type), and downloads other formats |
| `POST /api/attachments/{id}/library` | copies a chat attachment's retained original into the Library as the user's file; 409 when the original was not retained, 200 with `duplicate: true` and existing workspace links and modes kept when the bytes already exist |
| `POST /api/artifacts/{id}/library` | copies a generated image or audio file into the Library as the user's file; 404 for unknown ids, 200 with `duplicate: true` and existing workspace links and modes kept when the bytes already exist |
| `PUT /api/library/{id}` | body is exactly one of `{"workspaces":["id",...]}` (replace the tags), `{"global":true}`, or `{"remove_workspace":"id","when_last":"delete"}` (or `"global"`). Answers `{"file":...,"deleted":bool}`. Removing a file's only tag without `when_last` is 409 |
| `POST /api/library/{id}/reindex` | queues the file again |
| `DELETE /api/library/{id}` | removes the file |

Files in lists carry `global` and `workspaces` (ids). Errors: 413 too large, 415 unsupported or legacy type, 507 over quota, 404 unknown file or workspace, 409 too many files.

The Library page (sidebar, below Contacts) is laid out like Tasks and Contacts: a page head with Add files, a drop zone with the workspace to add to, a Search card (exact words, meaning or automatic), and a Files section whose heading shows the file count and space used against the quota. Each table row shows the name, status (Queued, Processing, Ready, Failed; Indexing while search by meaning is still being prepared; hover for what each means), type, size, **Used in** (read-only chips: Global or the workspace names) and an
actions menu: View (PDF and text files only), Download, Change where used…
(opens the checkbox group where Global clears and disables the workspace
boxes), Try again (failed files only) and Delete. Cut-short and orphaned files
get a notice above the table; a failed file shows its reason under its name.
The page refreshes while files are being processed.

The Library table and a `ref:file/ID` chat card offer the original for download; PDF and text files can also be viewed. Downloads use `nosniff` and a restrictive content security policy.

The workspace settings page also has a **Library files** section. It pages through all of that workspace's linked files (200 per page) with their status, chips and context-mode controls. It adds files tagged with the workspace, moves a global file in, makes a file global, removes the file from this workspace (a last tag asks: make it global, or delete), and deletes files. Chats can access all Library files.
