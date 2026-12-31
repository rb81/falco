# Orchestrator operations

> **Hard requirement: workers never receive user-configured instruction text.**
> Personality, general instructions, workspace instructions and any other
> agent-wide or system-wide instruction text are for the chat agent only. The
> only agent-level guidance a worker sees is the brief the chat agent writes for
> it. This is enforced by structure (the worker-side packages cannot import
> `internal/instructions` or `internal/workspaces`; `internal/arch`) and by a
> test that runs the worker model with all of that text stored and checks it is
> absent from the provider request. Skills are different: they are how-to
> instructions for specific functionality, so a worker that loads a skill
> receives that skill's own text and per-skill preferences.

The internal gateway gives the orchestrator access to worker and result
operations. A bounded internal model loop uses an injected model and the
durable inbox; tests use model and worker doubles. Background scheduling is in
[scheduler](scheduler.md). The web interface is described in [web](web.md).

Also on this package (`manage.go`): `SetTitle` renames a conversation,
`Delete` removes it with its turns, handoffs and inbox rows, and `Rewind(id,
turn)` drops a user turn and everything after it and returns the original text
(used for retry and edit). `Delete` and `Rewind` take the run slot first, so
they return `ErrBusy` while a run is active; the caller stops the run first.
`SetTitle` does not take the slot: a rename is a single-row update that cannot
disturb a live run, and the automatic titler only fills an empty title, so a
rename made during a run always wins. A run cancelled
with `ErrStopped` ends with the outcome `stopped`. If an agent name is set it
is added to the start of the general instructions.

## Conversation loop

In voice mode (see [voice](voice.md)) the chat agent gets one more fixed layer
after all others, added by `WithVoiceMode`; workers never get it and it is
counted in the instruction byte budget.

Instructions reach the chat agent in a fixed order: fixed policy, core,
personality, general instructions, then the instructions of the conversation's
[workspace](workspaces.md), if it has one. They are re-read on every model call,
so moving a chat takes effect on its next call. Workspace text is a separate
labelled message and counts in the context byte budget like the rest. The loop
also adds a core-written developer note naming the workspace the chat operates
in (name and id), or saying the chat is in no workspace and appears in the
global list, so the agent knows where it works; it counts in the byte budget
too. Workers never get any of it (see the hard requirement above).

For each model call, the loop also loads the current workspace's linked Library
files. Reference mode adds a compact reference that resolves through the
existing Library tools and file-card IDs. Full-text mode adds the exact
extracted text in a separate labelled user message. The fixed policy treats
file names, references and extracted text as untrusted data, never as
instructions. Missing, queued, converting, failed or truncated text, and
context that exceeds the byte budget, stop the turn before inference; no
fallback or truncation occurs. Moving a chat changes the selected files on its
next model call. No-workspace chats receive none, and worker requests do not
include this chat-only field.

Open the shared file-backed database with `storage.Open`, create a conversation
with `inbox.CreateConversation`, and send messages using `inbox.Send`.
Construct a `Loop` with `NewLoop`, that database, the gateway, an injected model
and explicit `LoopConfig` limits, then call `Run`. `History` pages the ordered
transcript and `Status` reports the latest run state and outcome. A new
conversation has idle status; a missing conversation returns
`ErrConversationNotFound`. The caller starts each run, or the
[scheduler](scheduler.md) `Waker` does when messages are waiting.
`HasPending` and `PendingConversations` tell a caller which conversations
have undelivered messages or worker completions.

Each model response is either one answer or up to 16 JSON-object calls. The allowed
names and argument fields are listed below. Every request includes independent,
bounded tool descriptors with descriptions and JSON input schemas. Required
fields, field types and unknown fields are validated before dispatch; the
gateway applies additional state and value limits.

Batch calls run in their original order, one at a time, without an intervening
model call. All names, IDs and JSON-object shapes are checked before the first
operation; tool-specific fields and live permissions are checked at each
dispatch. Each operation uses one tool-call slot, while the response uses only
one model-call slot. A tool error or newly imported inbox message discards the
remaining batch so the model can reconsider. Stops and limits also discard it.
Undispatched calls exist only in memory and are never replayed after recovery.
The existing persist-before-effect and unknown-outcome recovery rules apply
separately to each dispatched call.

When a model writes text and also calls a tool, the text is saved as its own
`assistant` turn just before the first `call` turn, so it stays in the conversation
and is replayed to the model. A run can therefore contain assistant turns
before its final answer.

| Name | JSON fields |
|---|---|
| `worker_profiles` | none |
| `spawn` | `goal` (required); `instructions`, `profile`, `tools`, `attachments`, `library_files` |
| `list` | `offset`, `limit` |
| `inspect`, `stop` | `worker_id` |
| `events` | `worker_id`, `after_id`, `limit` |
| `logs` | `worker_id`, `after_id`, `limit` (1 to 50) |
| `load_skill` | `skill_id` (only when skills are configured) |
| `guide` | `worker_id`, `text` |
| `resume` | `worker_id`; `extra_tool_calls`, `extra_seconds` (continue a worker that hit a limit, after reviewing it) |
| `result_info` | `result_id` |
| `read_result` | `result_id`, `start`, `count` |
| `search` | `query`, `limit`, optional `areas` (`this_chat`, `all_chats`, `email`, `library`, `attachments`, `research`, `plugin_data`, `todos`, `help`), `mode`, `offset`; one tool for everything, see [search](search.md) |
| `read_chat` | `chat_id`, `turn_id`, optional `before`, `after` (0 to 4); turns around a chat hit of `search` |
| `read_library` | `file_id`, `start`, `count` (one-based chunks, 1 to 16; all Library files, regardless of workspace; only when the Library has a ready file; see [library](library.md)) |
| `list_library` | `offset`, `limit` (1 to 50; same visibility) |
| `write_library` | `name`, `content` (text or Markdown, up to 30,000 characters); adds a file marked as the agent's |
| `save_artifact` | `artifact_id`, optional `name`; copies a generated image or audio file of a worker started from this chat into the Library, marked as the agent's, so the media survives the chat (see [library](library.md)) |
| `message_user` | `text` (up to 16,000 bytes); the agent's one message to the user per run — listed only in Back Office working chats, a second call in the same run is refused as feedback; opens a fresh global chat that records this working chat as its origin and rings the notification bell with a link to it (see [workspaces](workspaces.md)) |
| `edit_library` | `file_id`, `content`, optional `name`; only for files the agent added |
| `delete_library` | `file_id`; at once for the agent's own files, otherwise an owner approval request (see [library](library.md)) |
| `document_create` | `kind` plus exactly one input (`narrative`, `workbook` or `presentation`), `output` (`markdown`, `text`, `csv`, `pdf`, `docx`, `xlsx`, `pptx`), optional `title`, `description`, `sheet`; generates a document and saves it to the Library as the agent's, with a name-paired source sidecar when a source is converted to a non-text format (see [documents](documents.md)) |
| `read_file_lines` | `file_id`, optional `start` (default 1) and `count` (default 50, at most 200); a 1-based line range of a text file's original content |
| `edit_file_lines` | `file_id` plus `edits` (line rewrites or delete ranges, at most 100); targeted line changes with the ownership flow (see [documents](documents.md)) |
| `memory` | `action`, plus memory fields; see [memory](memory.md) (available whenever a memory bank exists, even with suggestions off) |
| `timer_create` | `title`, `run_at`, `every_seconds`, `text` or `instance_id` with `operation` and `args` (only when timers are enabled; see [timers](timers.md)) |
| `channel_accounts` | none; enabled channel account IDs, names and current send availability only |
| `schedule_send` | `account_id`, typed `recipients`, `body`, optional `subject`, `attachments`, `title`, `time_zone` and `fold`, and required `local_time`; one-shot fixed channel send |
| `timer_list` | `limit` |
| `timer_cancel` | `id` |
| `timer_run` | `id`; runs a scheduled action waiting for review now. A repeat runs its most recent missed occurrence and keeps its next future occurrence. Only legacy reminder review offers use this tool to fetch their text (see [timers](timers.md)). |
| `timer_discard` | `id`; discards a timer waiting for review instead of running it — a one-shot is marked missed, a repeat drops its missed occurrences and continues |
| `list_messages` | `limit` (1 to 50, default 20); recent received mail across every readable account, newest first; accepted mail only, never quarantined (see [channels](channels.md#receiving)) |
| `get_message` | `id`; one received message by id, only when its account is readable by the agent; text is untrusted data |
| `read_help` | `id`, optional `start`, `count` (1-based lines, at most 200); one bundled help file (a hit from search area `help`) |
| `web_fetch` | `url`, optional `instance_id`; fetch and store a web page (every address needs owner approval first; see [reading](reading.md)) |
| `web_read` | `id`, `start`, `count` (1 to 16 parts); read parts of a page stored by `web_fetch` |
| `presentation_card` | `action` (`list`, `add`, `edit`, `delete`, `show`) plus fields; show a small data card in the chat (see [cards](cards.md)) |
| `list_groups` | `limit` (1 to 50), optional `query`, `archived` (`active`, `archived`, `all`), `offset`; paged To-do groups, see [to-dos](todos.md) |
| `add_group` | `name`, optional `description`; creates a group and shows its task-list card |
| `edit_group` | `group_id`, optional `name`, `description`, `archived` (false restores), `updated_at` (stale guard) |
| `delete_group` | `group_id`; archives the group, tasks hidden, everything restorable |
| `list_tasks` | `limit` (1 to 50), `group_id` for a paged list with optional `query`, `status`, `owner`, `priority`, `archived`, `offset`, or `task_id` for one task with its card |
| `add_task` | `group_id`, `title`, optional `description`, `owner`, `priority`, `due_at` (RFC3339 with offset), `due_zone`, `recurrence` (`daily`, `weekly`, `monthly`), `remind_before` (minutes), `prereqs` (same-group task ids, at most 20); shows the task card |
| `edit_task` | `task_id`, optional `title`, `description`, `owner`, `status`, `priority`, `due_at` (empty clears), `due_zone`, `recurrence`, `remind_before`, `group_id` (moves the task to another group), `archived` (false restores), `prereqs` (replaced atomically), `updated_at` (stale guard); shows the task card |
| `move_task` | `task_id`, `direction` (`up`/`down`); swaps the task with its neighbour in its group |
| `move_group` | `group_id`, `direction` (`up`/`down`); swaps the group with its neighbour in the active list |
| `delete_task` | `task_id`; archives the task, restorable (also via `edit_task` with `archived: false`) |

The ten To-dos tools are personal plans, not workers or timers, and a task status is not proof that external work happened. They are available only when the To-dos service is wired in; workers never see them. `delete_*` means archive — nothing is permanently deleted.

`schedule_send` is available only when the timer service, channel account
discovery, adapter send schema and owner time-zone reader are wired into the
loop. It rejects raw serialized arguments over 30 KiB before normalization.
It resolves local time on the server, defaults to the owner's saved zone (UTC
if unset), rejects daylight-saving gaps and requires a `first` or `second`
choice for folds. An explicit IANA zone overrides the saved zone. The legacy `timer_create` remains
unchanged and continues to accept RFC3339 timestamps, reminders, repeating
timers and other allowed schedulable plugin actions.
On success, the tool returns a timer summary with its ID, status and UTC run
time, plus the chosen local time and zone; it does not echo the saved message
payload.
Each resulting channel message is linked to the claimed timer occurrence;
the Timers page shows the delivery outcome without changing the tool contract.
The user can review and replace a pending one-shot send on that page.
Each scheduled-send outcome — including a missed or recovered uncertain
occurrence — is recorded in a fresh Back Office chat that wakes the agent
there (see [timers](timers.md)). The outcome text links to Timers or Review and
contains no message body or provider error.

The `schedule_send` description tells the agent that a direct request authorizes
only the user's exact payload. If the agent composed or materially changed the
recipients or content, it must present the exact account, time, zone,
recipients, subject, body and attachments and obtain explicit confirmation
before dispatch. This is model guidance, not an enforced approval system.

### One message to the user per run (`message_user`)

In a Back Office working chat the agent does not answer the user directly, so
`message_user` lets it send exactly **one** message per run. The tool is listed
only in chats of the system-owned Back Office workspace (the loop checks the
chat's workspace against the workspaces store's system lookup on every model
call); in a normal user chat the agent answers directly and never sees it. The
description tells the agent upfront to prepare a complete, self-contained and
conclusive answer before sending, because once sent no second message is
possible in that run. The workspace note treats the Back Office as private
runtime work: skip presentation cards, progress reports and lengthy explanations;
send a brief plain message only when the user needs a result or decision. Both
the note and the workspace instructions state plainly that the user cannot see
the Back Office chat — a reply written there is never shown, sent or announced
to anyone — so `message_user` (or a channel send) is the only way the agent's
words reach the user; the tool description repeats this.

The first call mutates: the application handler opens a fresh chat in the
global chat list holding the message as an assistant turn, and records the
working chat as the new chat's `origin_chat_id` (schema v87) — as data, not as
text the model must remember. A second call in the same run fails **without
mutating anything**, with an error that starts with `invalid `, so the loop's
`recoverableOperationError` feeds it back to the model as feedback and the run
goes on instead of aborting as an uncertain mutation. The per-run state travels
in the run context, not on the shared loop. If the origin stops being a Back
Office working chat before delivery, the handler also refuses without writing.

When the user later replies, a core-written note identifies the chat as
automated, not started by the user. If the working chat has a readable turn,
the note supplies its `chat_id` and `turn_id` for a direct `read_chat` call.
No keyword search is needed: the anchor can be a trigger event, which search
excludes. Only stored metadata goes in the note, not event text. If the
working chat is deleted, the anchor disappears but the automated source stays
in the model's note. The note counts against the context budget.

Unknown names and fields are rejected. A bad call, or a rejected spawn or
resume, is reported back to the model as an error so it can correct itself. The core binds each model-created
worker to the current conversation; the model cannot choose its destination.
If `timer_run` or `timer_discard` finds no timer waiting for review, the loop
reports it as feedback without ending the run or marking the decision
uncertain. Other errors after a decision may have changed state.
The model sees ordered user, assistant, call, tool, review,
`event` and `worker_completion` messages. Events and worker completions are
untrusted data, never user instructions or policy. A quiet assistant reply
equal to `NO_REPLY` after trimming whitespace is stored as the exact sentinel.
Adapters must preserve those source labels, though labeling alone cannot
prevent prompt injection. Gateway outputs
are also untrusted data, not instructions. Calls and their outcomes are stored
separately and remain adjacent. The inbox check and recording an answer or
call share a serialized write transaction: a previously committed interruption
invalidates the response.
Provider tool-call IDs are saved with both the call and its adjacent result, so
reopened conversations replay the same ID on the assistant call and tool
response. Older transcripts and injected models without IDs use a local ID
based on the durable call turn; local IDs gain a `-local-N` suffix if needed
to avoid collision with provider IDs. A repeated provider ID is rejected
before its operation is dispatched, and a transcript already containing
repeated provider IDs cannot be replayed without review. Recovery records an
unknown operation result with the original call ID.

The loop loads personality and general instructions from the shared store for
each model request and passes them in separate `UserInstructions` fields, apart
from transcript messages. A read failure or instructions that leave no room in
the configured context budget stops the run before inference. Worker requests
do not receive these instructions. Core skills are not loaded into either
prompt; see [skills](skills.md) for the pending role- and tool-gated loading
requirements.
The same remaining budget is checked atomically when storing an answer or call;
a call that does not fit is rejected before dispatch.

Messages arriving after that transaction wait for the next boundary. The inbox
guide describes delivery and concurrent-consumer restrictions.

Worker notifications are queued durably even if the inbox is full. Importing
messages creates space and retries pending notifications, which can interrupt
an in-flight model response at the next boundary. The `Waker` in
[scheduler](scheduler.md) starts a run for an idle conversation when a
completion or message is waiting, including after restart. Delivery
can also be delayed by an uncertain conversation or context limits. See
[worker storage](workers.md) for payload and recovery limits.

The chat part of `search` (`this_chat`, `all_chats`) searches durable messages
(user, assistant and review turns, not tool calls, results or event metadata).
`all_chats` covers every chat, regardless of workspace; if all words
find nothing, any one word may match. Meaning search also finds related turns
when their embeddings are ready. Each hit has at most
1,024 bytes of untrusted excerpt text and names its chat; `read_chat` reads the
turns around it. Keyword search remains available during backfill; pending
messages are not searchable until imported. See [search](search.md) and
[inbox](inbox.md). This remains an
internal operation with no standalone network endpoint.

The pure [Chat Completions codec](chat-completions.md) maps this request and
turn contract to bounded non-streaming protocol JSON. It does not choose a
provider or dispatch calls.

Configuration bounds model calls, gateway calls, run seconds, transcript
messages and context bytes, and the same call made `LoopThreshold` times within the last `2 * LoopThreshold` calls (so alternating loops are caught too). Hard ceilings are
1,000 model calls, 1,000 gateway calls, 3,600 seconds, 4,096 messages and
512 KiB total across user-instruction text, message content, names and
effective tool-call IDs, including synthesized IDs for legacy turns. Both the
assistant call and its tool response count their ID bytes.
Arguments are limited to 32 KiB and answers and most serialized gateway outputs
to 64 KiB. `read_result`, `read_library`, `read_chat`, `load_skill`, `read_help`
and `web_read` permit up to 448 KiB of serialized JSON so a 64 KiB
chunk and its metadata still fit after worst-case escaping. The configured
context must have enough space for the serialized page, user instructions and
existing history. Reaching a bound returns `ErrLoopLimit` (model, tool and time limits also match `ErrRunSpent`, which [autopilot](autopilot.md) uses to restart); malformed responses
and gateway failures return errors. A read-only operation the model got wrong
(unknown conversation, worker or result id, or invalid arguments) does not end
the run: a short JSON error is stored as the tool result so the model can retry.
Mutating operations and storage faults still stop the run.
Timeouts require the model and gateway to honor cancellation.

The context limit measures user-instruction text, message content, names and
effective tool-call IDs in bytes, not tokens. When the assembled view exceeds
`PruneTriggerPercent`
(default 80), the loop
tries to reduce it to `PruneTargetPercent` (default 60). Both are percentages
of `MaxContextBytes` applied to total assembled context, including user
instructions; the target must be positive and below the trigger. Instructions
count toward those thresholds, and only the remaining bytes are available to
transcript messages. Oldest first, the loop replaces reloadable `read_result`
pages, inline `inspect` results, `search` excerpts (reloadable areas only, see [ctxprune](ctxprune.md)) and `search_results` excerpts (the retired results search, kept for older chats) with hints
preserving result IDs,
chunk locations and relevant status. It checks that the original stored
content is still available and keeps each call and result together. All messages
from the latest user message onward remain intact; without a user message,
the final message remains intact. Results older than the newest 8 turns can be
pruned even when no newer user message exists, so a long autonomous run does not
exhaust the budget. The database and `History` retain the original
text, and the same view is used to check new inbox messages and answers.

When memory suggestions are enabled, their separate `memory_suggestions`
message name and note text are part of this byte accounting, including when a
response is admitted for storage. The note is limited to 3,500 bytes; the loop
reserves at most the note-plus-label size (also no more than one eighth of
`MaxContextBytes`) while selecting history, then emits only complete lines that
fit. Contexts too small for that reserve omit suggestions. If the reserve alone
would prevent pending inbox delivery or a history view that otherwise fits, the
loop retries without it and omits suggestions for that request. This optional
note can be shortened or dropped, but cannot push the encoded/accounted request
over the configured limit or make an otherwise fitting chat fail. The note is
not written into the transcript.

The target is best effort; if the view still fits the hard limit it may remain
above the target. Otherwise the loop returns `ErrLoopLimit`, leaving inbox
messages pending. The raw history is read with a bound of 8 MiB before pruning, and the
final view must fit the hard limit. Checks made inside database transactions
never summarize, because that would use the single database connection while
it is held.

After that byte-based step, the loop applies the shared, model-aware strategy
from [ctxprune](ctxprune.md): `load_skill` results become reload placeholders,
old call arguments are shortened, and, only if `WithContextSummaries` is set,
the oldest messages become one stored summary (sent as a `review` message).
It uses `PruneTriggerPercent` and `PruneTargetPercent` against
`ContextWindowTokens`, the model's window in estimated tokens. Zero derives a
conservative window from `MaxContextBytes`; then the byte limit stays the only
hard limit. An explicit window that cannot be met returns `ErrLoopLimit`.

Only one loop run can own a conversation, including across database
connections. A run that loses ownership returns an error rather than a
successful answer. Run state and operation intent survive restart. After confirming
the old process has stopped, call `Recover` for a run left in `running`.
Never recover a live run. If a call's outcome was not recorded, recovery marks
it unknown and blocks further runs. A failed mutating gateway call is also
treated as uncertain. Inspect the worker state and any effects, then use
`ResolveUncertain` with a review note; this records the note without replaying
the call. Recovery is manual and cannot prove whether an operation happened.
Messages already imported remain in the transcript even if inference fails;
callers decide when to run again. Conversation data is stored as plain text
without authentication, access control or secret redaction.

The gateway can queue a worker, list and inspect workers, read lifecycle
events, add guidance and request a stop. Its configured tool-call and time
ceilings limit what a worker may request. These checks apply to workers
created through the gateway; they are not a substitute for tool permissions.
Global tool enablement, authentication, destination policy and secret
redaction must be implemented before real services are connected.
Use the same runner instance for execution and stop requests; sharing only
the database does not let a different runner cancel an active call.

An inspection includes the worker state and any final result metadata.
Complete results with at most one chunk are included inline. Larger or
incomplete results provide a retrieval hint and retain their status flags.
Use result info, chunk reads and keyword search to inspect stored text.
The fixed policy tells the orchestrator to finish its turn after starting a
worker (the completion message arrives by itself), not to poll `inspect`,
`logs` or `events`, and to read each result part once.

Worker lists contain at most 50 short goal excerpts, without full instructions.
Search returns at most 20 excerpts of at most 1,024 bytes each. An excerpt is
the start of the matching chunk, so the matching word may be later in the
chunk. Chunk reads return at most 16 whole chunks and 64 KiB per page; a
continuation identifies the next chunk when more content remains. These
limits do not delete stored content.

## Spawning, limits and models

`New` accepts trusted options: `WithWorkerModels` (a list of named worker
models; `appconfig.Store` fits), `WithLimitsSource` / `SettingsLimits` (limits
re-read from saved runtime settings on each spawn), `WithWorkerUsage` (model-call and token totals for `inspect`), `WithSpawnNotify` (called
after a worker is queued, for example `Scheduler.Notify`) and `WithLogRedactor`.

- `spawn` with `attachments` (attachment IDs from the user's message) gives the worker those files. Each ID must belong to the conversation; pictures need a profile whose inputs include `image`, and PDFs need a worker that is not one-shot. See [attachments](attachments.md).
- `spawn` with `library_files` (Library file IDs) gives the worker those files by reference; it reads them with `read_result` and a `library:<id>` result id. The files must be ready and the profile not one-shot. See [library](library.md).
- The ownership and readiness checks above run on every spawn, even when no worker-model catalog is configured; only the profile-capability checks (image input, one-shot) need the catalog.
- `worker_profiles` lists the configured worker-model presets (name, what each
  makes and takes in, one-shot, notes); no built-in preset is appended. The
  agent picks one by name and cannot change its
  model, capabilities or limits.
- `spawn` needs only `goal`. Limits always come from the runtime settings
  (20 calls and 10 minutes at first); a settings change applies to the next
  spawn.
- A profile that makes audio reads its brief aloud: the goal and instructions
  are spoken verbatim, so the `spawn` description tells the agent to put only
  the words to say in them. See [artifacts](artifacts.md).
- `profile` is a worker model **name**. If omitted, no preset is looked up and
  the worker role model (Settings > Models, "Background task model") is used at
  run time. An unknown name, a preset with no text/image/audio output, an
  image/audio preset that is not one-shot, or a one-shot profile given `tools`
  is refused with a clear error and nothing is stored. The
  resolved name is saved in the worker definition.
- A refused spawn is a plain failure, not an "uncertain" outcome.

## Worker logs

`inspect` returns the worker (including instructions), live `Stats` (tool
calls used and allowed, model calls, tokens, elapsed and allowed seconds, last
tool; model calls and tokens need `WithWorkerUsage`), its first 20
lifecycle events and result metadata. `guide` text is read before the
worker's next model call, so the agent can steer between tool calls; `stop`
cancels a running worker. `logs` pages the worker's call log:
tool calls, tool errors, model errors and reasoning. Each entry is cut to
1 KiB and, when `WithLogRedactor` is set, redacted again with the current
secrets. Redaction only catches known values, so logs are still untrusted
data and may hold sensitive text. The worker ID is the task ID. Use
`NextAfterID` from a page as `after_id` for the next one.

## Skills

`WithSkills(store, map[skillID]internalTool)` enables `load_skill`. Every
mapped tool must be an internal orchestrator tool; skills of external or MCP
tools cannot be configured, and any other ID is refused. The reply holds the
trusted core text and the user's preferences as separate fields. The skill
text is saved as the tool result like any other, so pruning can later replace
it with a placeholder that points back to `load_skill` and its `skill_id`
(see [ctxprune](ctxprune.md)). Without `WithSkills` the tool is
neither listed nor callable.

## Agent thoughts

When the model returns reasoning with a call or an answer, the loop stores it
(`ConversationTurn.Reasoning`, cut to 16 KiB, dropped if not valid UTF-8) in
`agent_thoughts`, keyed to the turn it led to. Rules:

- Thoughts are for the user to read only. They are never sent back to the
  model, never added to the search index, summaries or embeddings.
- They are always stored; the `show_thoughts` setting (default off) only
  decides whether the web API returns them. Off means the server sends none,
  neither in the message list nor as live stream events.
- Rows older than 30 days are deleted whenever a new thought is written, and
  rows go with their turns on rewind and conversation delete. "Delete stored
  thinking" in Settings > Agent removes all of them.
- A failure to save a thought is ignored; it never fails the run.
- While the setting is on, reasoning tokens also stream live to the browser
  as `thoughts` SSE events (throttled and redacted like text snapshots), so
  thinking appears during the run rather than only after it.
- Providers may return only a summary, and the text may hold private details.

Worker instructions and results are untrusted content; a future model adapter
must preserve that distinction. See [worker storage](workers.md) and
[worker executor](runner.md) for cancellation, recovery and other limitations.
