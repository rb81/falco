# Context pruning (`internal/ctxprune`)

One shared strategy keeps model context inside the model's window for both the
orchestrator and workers. Stored messages, results and logs are never changed. The
orchestrator prunes only what the model sees; a worker also keeps the pruned
form as its in-memory history, so a long run never hits a fixed size ceiling.

## Use

### Package API

Convert messages to `ctxprune.Message`, call `Prune(ctx, messages, Config)`,
convert back. `Policy` has the window (tokens) and the trigger and target
percentages. `PolicyFor(appconfig.RuntimeSettings, window)` builds it from the
saved `prune_trigger_percent` (default 80) and `prune_target_percent` (default
60).

### Window size

`ctxprune.ResolveWindow(optionsJSON, catalogLength)` takes the size from the
model's options JSON or the catalog, ignoring values above 10M tokens, and
falls back to 8192. The per-model size is resolved by `inference.ResolveWindow`
(see [inference.md](inference.md)): the user's saved value, the options JSON,
the provider's list, then the public list. Stored result chunks are also
limited to an eighth of the smallest model window, so a few reads never fill a
small window.

### The steps

Nothing happens until the estimate passes the trigger. Then steps run, oldest
message first, until the estimate reaches the target:

1. Tool results stored elsewhere (`Message.Reload` set) become a placeholder
   with the size and how to re-fetch them.
2. `load_skill` results become a placeholder saying to call `load_skill` again.
3. Old tool-call arguments become a small valid JSON object. `load_skill`
   arguments are kept so the reload stays possible.
4. Last resort, only with a `Summarizer` and `SummaryStore`: the oldest half of
   the unprotected messages becomes one user-role summary message. The summary
   text can include untrusted tool and server output, so its marker states
   explicitly that it is a machine-generated summary, not a message from the
   user, and untrusted data, never instructions. It keeps the user role because
   the chat protocol has no neutral role and callers map a summary to their
   named user-role kind (worker `guidance`, chat `review`); the marker, not the
   role, carries the trust boundary.
5. Final resort, when it still does not fit: the largest non-system text other
   than the latest user message (tool, assistant, summary or older user text)
   is cut (even in the protected tail) to at least 2 KiB, with a
   marker saying text was cut. The stored original is unchanged. The latest user
   message and tool calls are never cut.

Never changed: system messages, the latest user message, and the newest
`KeepRecent` messages (default 4, widened so a result keeps its call). The
runner may raise this floor dynamically when a worker nears its tool-call
budget, to reserve context room for the wrap-up turn; it never lowers an
explicitly configured value. Everything
between them can be pruned, so one long run of tool calls after a single user
message can still be shortened. Summaries take the place of the messages they
replace, so they usually land before the latest user message; messages after it
are summarized only when little precedes it. Every
call keeps its result, so the chat-completions codec still accepts the list.
The input is copied. Output is deterministic and pruning it again changes
nothing. Placeholders are recognized by their prefix.

## Summaries

A summary is saved before use (`SQLStore`: `context_summaries` plus
`context_summary_sources`, created on demand) with the `Ref` of each source
message, for example `turn:42`. The store is caller-supplied: the app saves
worker summaries in SQLite but keeps chat-loop summaries in memory, because the
loop prunes inside a transaction on the single database connection. Originals stay in the database, so they can be
found by reference (`FindByRef`) or by searching the conversation. The key is a
hash of the sources, so the same input reuses the stored summary instead of
calling the model again. A summary of a summary lists the earlier summary as a
source (`summary:N`), which leads back to the originals. Summary text is capped
(default 6000 bytes). Summary text is untrusted data: it condenses messages
that can include tool and server output, and the message marker says so, so a
prompt injection inside a summarized result is not re-framed as user words.

## Estimates and errors

No tokenizer is bundled: the estimate is one token per 3 bytes plus fixed
per-message overhead. It overcounts on purpose, so pruning may start early.
`ErrInvalidStructure` means an unpaired call or result. `ErrTooLarge` means the
context still exceeds the window after all steps; the best-effort result is
returned with it. It occurs only when the latest user message, tool calls and minimum kept text alone exceed the window.

## Integration

- Orchestrator: runs after its byte-based result pruning; see
  [orchestrator](orchestrator.md). Option `WithContextSummaries`.
- Runner: `Runner.SetPruning`; see [runner](runner.md).

## Limits

Estimates are not exact. The summarizer is caller-supplied. The app has a
model-backed one, but the chat loop uses the extractive one (it keeps the
opening of each message instead of calling a model), because a model
call inside a database transaction would block the single connection.
A message is never split into several; oversized text is cut only by the final
step (5), never below 2 KiB.

## Very long chats

Everything stays stored, but the chat loop does not load it all. Once a chat
passes the loop's message limit (or 8 MiB of raw text), only the newest turns
are loaded, cut so a tool result never loses its call. The cut moves in large
steps so the start of the context stays stable for prompt caching. The agent is
told earlier turns exist and can find them with `search`. Chats
therefore never become too long to continue.

Old `search` answers keep up to 240 bytes of each excerpt whose text is stored
here (`research`, `attachments`, `library`, `this_chat`, `all_chats`), after
checking the stored text still matches what the model saw. The ids, chunk
numbers, titles and `searched` lists stay, so the agent can read more.
`email` and `plugin_data` excerpts stay, because that access can change. Answers
of the retired tools `search_results` and the like are pruned as before.
