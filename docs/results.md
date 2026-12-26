# Results

`internal/results` keeps the output of worker tool calls so it can be read and
searched later without filling the model's context. It keeps its rows in the
application's database (`falco.db`), opened through `internal/storage`; the
worker, result and runner stores must all share that one file
(`internal/orchestrator/gateway.go`).

- **Save:** one call stores a result and all its chunks in one transaction.
  Text is cut at the size limit (default 4 MiB) on a character boundary and
  marked `truncated` and `incomplete`. `SaveTx` does the same within a
  caller-owned transaction on the same database.
- **Chunks:** numbered from 1, about 8000 bytes by default (the app sets it from
  the chunk setting). Splits prefer line ends and never break a UTF-8 character.
  Changing the size affects only results saved afterwards.
- **Read:** `Info` gives metadata only. `Read` returns up to 100 chunks from a
  chunk number. `ListForTask` returns up to 50 result summaries (oldest first)
  for one task, used to build the wrap-up manifest — the list of stored
  results a worker is shown when it runs out of budget
  (`internal/runner/readresult.go`).
- **Search:** each word in the query is matched literally (all must appear) over
  every chunk. Queries are at most 1024 bytes; pages hold up to 100 chunks.
  `SearchOrigin` restricts results to uploaded documents or other tasks before
  applying pagination.
  The Tasks page uses this for its finished-answer search: the list's search
  box queries `GET /api/results/search`.

## Media

`Input.Media` carries generated images and audio. `Save` checks them (see
[artifacts](artifacts.md)) and stores them in the same transaction as the
result.

- **Footer:** a `Generated media (stored separately, not shown here):` heading
  plus one `- artifact:ID (kind, mime, N bytes)` line per item, appended after
  the text limit is applied, so the footer is never cut.
- **Rejection:** one bad item fails the whole save; the runner then saves the
  text alone with a note that media was discarded.
- **Cap:** text + footer together may not exceed the content store's 16 MiB
  hard limit; text is shortened to fit and the result is marked truncated.
  `Bytes` includes the footer.

`Result.Artifacts` lists the stored metadata (never the bytes).

## Limits

Invalid UTF-8, an empty task ID, more than 8192 chunks or a bad range are
rejected with an error. An unknown result returns `ErrNotFound`.

Result text is stored in the [content store](content.md) (kind `result`, ref = result id). `results` keeps only the task, tool and completion facts. Deleting a result removes its content.
