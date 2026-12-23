<!-- Describes the content store: how searchable text is saved, chunked, searched and read. -->
# Content

`internal/content` is the one place for text the agent may search or read later:
worker results, messages, library files and plugin records that are
declared as content. Callers save, search, read and delete. They never deal with
chunks or vectors. Moving the existing sources onto it is done one source at a
time; until a source moves, it keeps its own tables.

## How it works

- **Items.** One piece of text from one source. An item has a `kind` (the source,
  such as `result`), a `ref` (which text within that source), an optional
  workspace and thread, and a short title. Saving the same `kind` and `ref` again
  replaces the old item, its chunks and (later) its vectors. Bundled saves are
  the exception: `SaveBundled` skips the write when nothing changed (see below).
- **Chunks.** Saving cuts the text into chunks (1000 bytes by default; worker results use the user's chunk-size setting) in the same
  transaction. Cuts prefer a blank line, then a line end, a sentence end and a
  space, and never split a UTF-8 character. Chunks do not overlap, so reading
  them in order gives back the exact text. Chunking always happens, with or
  without embeddings.
- **Keyword search.** SQLite FTS5 over the chunks. Each word is matched literally
  and all must appear, best match first (BM25). Query syntax is never
  interpreted.
- **Read.** `Info` gives metadata. `Read` returns up to 100 chunks from a chunk
  number; paging from chunk 1 reads a whole item.
- **Delete.** Removes the item, its chunks and its search entries together.
  `DeleteTx` does the same inside a transaction the caller owns, so a source
  can delete its own rows and its index entries together or not at all.
- **Embedding queue.** Each chunk has an `embed_state` (`pending`, `done`,
  `skipped`, `failed`) and a reason. The embedding layer ([embeddings.md](embeddings.md)) works from it;
  keyword search never waits for it.

## Scope

Every item carries a workspace (empty means global) and an optional thread.
`Search` applies the supplied filter: a workspace filter includes its own
items and global items, while `Everywhere` includes all workspaces. Agent
retrieval uses `Everywhere` where workspace links are organizational rather
than access controls. The filter lives in `ScopeFilter`, which vector search
also uses, so both paths agree.

`RefPrefixes` narrows a search to items whose ref starts with one of the
prefixes (matched as plain text, not a pattern). A source builds this list from
eligible local instances; plugin records and mail use it to enforce eligibility.
Result searches can also filter by a literal task-ID prefix, or its complement,
before ranking and paging.
`ChunkItemsByID` maps already-scoped chunk IDs to their items without loading
their text; it does not apply access checks itself.

## Limits

| Limit | Value |
| --- | --- |
| Item size | 4 MiB; longer text is cut and marked `truncated` |
| Chunk size | 1000 bytes |
| Page size | 100 chunks |
| Query size | 1024 bytes |
| Kinds per search | 16 |

Item and chunk ids are never reused (`AUTOINCREMENT`), so an id held by a caller
cannot later point at different content. Invalid UTF-8, empty or malformed kinds
and refs, and out-of-range pages are refused with `ErrInvalid`. Stored text is
untrusted data: whatever shows it to a model must say so.

Vectors, hybrid search and the background embedding worker are in [embeddings.md](embeddings.md). Plugin records are indexed under kind `record` ([plugin-records.md](plugin-records.md)); accepted mail under kind `mail` ([mail-search.md](mail-search.md)); Library files under kind `library` ([library.md](library.md)); bundled help files under the reserved kind `help` ([help center](help-center.md)).

Some kinds are reserved for bundled application assets: `Save` and `SaveTx` refuse them with `ErrInvalid`, and only `SaveBundled` may write them, so no user, model, plugin or network path can forge bundled content. `SaveBundled` replaces a changed item as usual (old chunks and vectors go, new chunks queue as pending), but it skips the write entirely when the stored item is identical: same title, workspace, thread, bytes, chunk count and a stored hash (sha256) for every planned chunk, in number order. Unchanged bundled content therefore keeps its chunk rows, their `embed_state` and their vectors, and nothing is re-queued — which is why seeding a bundle at every startup (the help center) does not re-embed it. Only a changed bundled file is replaced and re-embedded.

Chat user and assistant turns, user-written review notes and worker-completion
messages use kind `chat`, with the turn ID as ref and conversation ID as thread.
A durable bounded worker backfills older turns while their existing keyword
index remains available. Edits, rewinds and deletion remove old chunks and
vectors; changed turns queue again. Empty, invalid and oversized turns are
reported rather than silently claimed as indexed. Events, the `NO_REPLY`
sentinel, calls and tool results are not indexed as chat text. Contact notes
belong to the contacts store; skills, preferences and instructions are
configuration, not general content sources.
