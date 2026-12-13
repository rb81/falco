# Orchestrator operations

The internal gateway gives the orchestrator access to worker and result
operations. A bounded internal model loop uses an injected model and the
durable inbox; tests use model and worker doubles. There is no scheduler, UI
or network integration.

## Conversation loop

Open the shared file-backed database with `storage.Open`, create a conversation
with `inbox.CreateConversation`, and send messages using `inbox.Send`.
Construct a `Loop` with that database, the gateway, an injected model and
explicit `LoopConfig` limits, then call `Run`. `History` pages the ordered
transcript and `Status` reports the latest run state and outcome. A new
conversation has idle status; a missing conversation returns
`ErrConversationNotFound`. The caller starts each run; queued messages do not
start one automatically.

Each model response is either one answer or one JSON-object call. The allowed
names and argument fields are listed below. Every request includes independent,
bounded tool descriptors with descriptions and JSON input schemas. Required
fields, field types and unknown fields are validated before dispatch; the
gateway applies additional state and value limits.

| Name | JSON fields |
|---|---|
| `spawn` | `goal`, `instructions`, `model`, `tools`, `max_tool_calls`, `max_seconds` |
| `list` | `offset`, `limit` |
| `inspect`, `stop` | `worker_id` |
| `events` | `worker_id`, `after_id`, `limit` |
| `guide` | `worker_id`, `text` |
| `result_info` | `result_id` |
| `read_result` | `result_id`, `start`, `count` |
| `search_results` | `query`, `offset`, `limit` |
| `search_conversation` | `conversation_id`, `query`, `after_id`, `limit` |

Unknown names and fields are rejected. The core binds each model-created
worker to the current conversation; the model cannot choose its destination.
The model sees ordered user, assistant, call, tool, review and
`worker_completion` messages. The latter contains untrusted worker output and
summary, never user instructions or policy. Adapters must preserve that
distinction; labeling alone cannot prevent prompt injection. Gateway outputs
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
an in-flight model response at the next boundary. No scheduler wakes an idle
conversation: callers must run it again, including after restart. Delivery
can also be delayed by an uncertain conversation or context limits. See
[worker storage](workers.md) for payload and recovery limits.

`search_conversation` searches durable transcript turns in the specified
conversation, including other conversations. Its required limit is 1 to 8;
each hit contains at most 1,024 bytes of untrusted excerpt text. Pass the last
hit's `ID` as `after_id` to continue (default 0). Query and conversation ID
are bounded to 1,024 UTF-8 bytes. Search is keyword-only and uses the
[inbox search](inbox.md) rules; pending messages are not searchable until
imported. This remains an internal operation with no network endpoint.
Future application integration must enforce conversation authorization and
secret redaction before exposing search or its results.

The pure [Chat Completions codec](chat-completions.md) maps this request and
turn contract to bounded non-streaming protocol JSON. It does not choose a
provider or dispatch calls.

Configuration bounds model calls, gateway calls, run seconds, transcript
messages and context bytes, and identical consecutive calls. Hard ceilings are
1,000 model calls, 1,000 gateway calls, 3,600 seconds, 4,096 messages and
512 KiB total across user-instruction text, message content, names and
effective tool-call IDs, including synthesized IDs for legacy turns. Both the
assistant call and its tool response count their ID bytes.
Arguments are limited to 32 KiB and answers and most serialized gateway outputs
to 64 KiB. `read_result` permits up to 448 KiB of serialized JSON so a 64 KiB
chunk and its metadata still fit after worst-case escaping. The configured
context must have enough space for the serialized page, user instructions and
existing history. Reaching a bound returns `ErrLoopLimit`; malformed responses
and gateway failures return errors.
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
pages, inline `inspect` results and `search_results` excerpts with hints
preserving result IDs,
chunk locations and relevant status. It checks that the original stored
content is still available and keeps each call and result together. All messages
from the latest user message onward remain intact; without a user message,
the final message remains intact. The database and `History` retain the original
text, and the same view is used to check new inbox messages and answers.

The target is best effort; if the view still fits the hard limit it may remain
above the target. Otherwise the loop returns `ErrLoopLimit`, leaving inbox
messages pending. Results in the latest user turn can exceed the context limit
until a later user message makes them eligible for pruning. The loop does not prune skills, summarize
history or count model tokens.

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

Worker lists contain at most 50 short goal excerpts, without full instructions.
Search returns at most 20 excerpts of at most 1,024 bytes each. An excerpt is
the start of the matching chunk, so the matching word may be later in the
chunk. Chunk reads return at most 16 whole chunks and 64 KiB per page; a
continuation identifies the next chunk when more content remains. These
limits do not delete stored content.

Lifecycle events currently record state changes and reason codes, not a full
model or tool-call log. Completion notifications are not yet automatic.
Worker instructions and results are untrusted content; a future model adapter
must preserve that distinction. See [worker storage](workers.md) and
[worker executor](runner.md) for cancellation, recovery and other limitations.
