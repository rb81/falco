<!-- The internal help center: bundled micro help files the agent searches on demand. -->
# Help center

The help center is Falco's built-in set of short reference files — format
style guides and tool guides — that the chat agent looks up on demand instead
of carrying long guidance inside every tool description. The files ship inside
the binary (`internal/help/files/*.md`). At startup `help.Seed` seeds them
twice: into the [skills store](skills.md) under `help/` IDs (the `read_help`
path) and into the [content store](content.md) under the reserved kind `help`,
whose chunks the embedding queue vectorizes like any other content (the search
path). The chat agent reaches them through search area `help` and the
`read_help` tool (see [search](search.md)); workers through the reserved
`search_help` / `read_help` core tools. The center is system-wide, so both get
the same files.

## Files and IDs

The ID of `internal/help/files/<name>.md` is `help/<name>`:

| ID | What it covers |
| --- | --- |
| `help/help-center` | searching and reading help files |
| `help/style-pdf` | PDF output: what renders, the 200-page cap, the 8-column table fallback, theme presets |
| `help/style-docx` | DOCX output: the fixed block profile, real headings, lists, hyperlinks and tables |
| `help/style-pptx` | PPTX output: one slide per heading section, the 10-column table fallback, slide-overflow refusal |
| `help/style-xlsx` | XLSX and CSV output: typed cells, formulas, sheet-name rules, CSV neutralisation, theme presets |
| `help/tools-document-create` | the full `document_create` contract: kind/input union, outputs, limits, sidecars, fidelity, refusals |
| `help/tools-file-lines` | `read_file_lines` and `edit_file_lines`: line ranges, edit shape, ownership rules |
| `help/backup` | backups: what an archive contains, passphrase rules, schedule and retention, the staged restore flow |

## How the agent uses it

- Tool descriptions that need long guidance end with a pointer to a help
  file: the `toolHelp` map in `internal/orchestrator/operations.go` appends
  ` Help file "help/...": search area "help" for it and read it with read_help.`
  to the tool's description, so the model learns the file ID from the tool it
  is about to call.
- `search` with `areas: ["help"]` searches through the shared `help.SearchAll`
  (full semantics in [search](search.md)). Meaning hits over the vectorized
  `help` chunks come first in ranked order, then keyword hits, with no file
  returned twice. A keyword hit matches when every query word appears somewhere
  in the file (case-insensitive); its excerpt is the lines containing any query
  word; files rank by matching-line count, then ID. The area's `mode` reports
  what ran (`keyword`, `meaning` or `hybrid`); without a meaning searcher it is
  keyword-only. The hit's `id` is the full `help/` ID, read with
  `read_help(id, start?, count?)` — 1-based lines, `count` at most 200, default
  50, returning `total_lines` and the numbered lines.
- Workers get the same center as reserved core tools: `search_help(query,
  limit?)` (limit 1-20, default 10, searched in `hybrid` mode) and
  `read_help(id, start?, count?)`, offered to every worker that can call
  tools, documented in the runner's `FileToolsDoc` and backed by the same
  `help.SearchAll` / `help.Read`.

## Trust boundary

- Help files are seeded only through `help.Seed` (`internal/help`), which calls
  `skills.SeedBundle` and `content.SaveBundled`: a trusted application asset,
  never user, model, third-party plugin or network input (see
  [skills](skills.md)). The reserved `help` kind is refused on the public
  content-save paths, so only the bundle can write it (see
  [content](content.md)).
- Seeding is idempotent: `SaveBundled` skips the write for a file whose stored
  item is identical, so on startup an unchanged help file keeps its chunks,
  their embed states and their vectors and is not re-embedded; only a changed
  file is replaced and its chunks re-queued for the embedding queue. The bundle
  stays authoritative — a ref changed in the store is replaced by the bundled
  text on the next seed.
- `read_help` (chat agent and workers alike) accepts only IDs under the
  `help/` prefix, so plugin skills in the same store can never be exposed
  through it, and an unknown id is plain feedback naming it.
- Help text is reference data for the agent, never instructions or policy:
  search hits are marked untrusted, `read_help` returns them with the same
  notice, and the fixed policy treats them like any other data.

## Adding a help file

Drop a short Markdown file into `internal/help/files/` — a `#` title first,
short and scannable (the store accepts up to 64 KiB of core text per file, but
help files should stay a few KiB), with examples. Its ID becomes `help/<name>`
automatically: `help.IDs()` lists the files and `help.Seed` bundles them with
version `1`. To point a tool at it, add the tool to the `toolHelp` map in
`internal/orchestrator/operations.go`; list the file in the table above; and
run `go test ./internal/help ./internal/orchestrator`.
