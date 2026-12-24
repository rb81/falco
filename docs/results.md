# Results

`internal/results` keeps the output of worker tool calls so it can be read and
searched later without filling the model's context. It uses its own SQLite
database through `internal/storage`.

- **Save:** one call stores a result and all its chunks in one transaction.
  Text is cut at the size limit (default 4 MiB) on a character boundary and
  marked `truncated` and `incomplete`. `SaveTx` does the same within a
  caller-owned transaction on the same database.
- **Chunks:** numbered from 1, about 8000 bytes by default (the app sets it from
  the chunk setting). Splits prefer line ends and never break a UTF-8 character.
  Changing the size affects only results saved afterwards.
- **Read:** `Info` gives metadata only. `Read` returns up to 100 chunks from a
  chunk number. `ListForTask` returns up to 50 result summaries (oldest first)
  for one task, used to build the wrap-up manifest.
- **Search:** each word in the query is matched literally (all must appear) over
  every chunk. Queries are at most 1024 bytes; pages hold up to 100 chunks.
  `SearchOrigin` restricts results to uploaded documents or other tasks before
  applying pagination.
  The Tasks page uses this for **Search what workers found**.

## Media

`Input.Media` carries generated images and audio. `Save` checks them (see
[artifacts](artifacts.md)), stores them in the same transaction as the result,
and appends a footer naming each as `artifact:ID (kind, mime, size)` after the
text limit is applied, so the footer is never cut. A rejected item fails the
whole save; the runner then saves the text alone and notes that media was
discarded. `Result.Artifacts` lists the stored metadata (never the bytes).
The content store has a hard 16 MiB limit including the footer. At that
boundary, text is shortened further if needed to fit the complete footer,
and the result is marked truncated. `Bytes` includes the footer.

## Limits

Invalid UTF-8, an empty task ID, more than 8192 chunks or a bad range are
rejected with an error. An unknown result returns `ErrNotFound`.

Result text is stored in the [content store](content.md) (kind `result`, ref = result id). `results` keeps only the task, tool and completion facts. Deleting a result removes its content.
