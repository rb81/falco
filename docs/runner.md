# Worker executor

The runner executes one queued worker at a time per `RunNext` call. Its model
and tool dispatcher are injected interfaces; tests use doubles. In the wired
application (`internal/app`) the real model resolver, tool dispatcher and
redactor are connected.
The separate [worker tool dispatcher](tool-dispatch.md) can be injected, but
its executor, bindings and approvals require trusted application setup.

The caller supplies worker and result stores over the same file-backed database,
a model, a tool dispatcher, a concurrency limit and a loop threshold. The
constructor rejects different files and independent in-memory stores. Use one runner
per application: its concurrency limit is in-process, not a distributed lock.
The caller is responsible for scheduling `RunNext`, startup recovery and
exclusive application ownership. `SetLoopThreshold` and `SetAssociations`
change the loop threshold and the tool associations of a running runner; they
apply to the next step.

Each model turn requests up to 16 tools or returns a final output and summary.
Calls in a batch run sequentially through the same permission, stop, loop and
budget checks as individual calls. The runner checks all names, IDs and
JSON-object arguments before the first call; tool-specific validation stays
with the dispatcher. It does not call the model between successful batch calls.
New guidance, newly loaded skill text or a tool error discards the remaining
calls and asks the model again. Stops, limits and recovery also discard
undispatched calls; batches are not durable queues.
Workers are given a built-in `finish` tool (strict `output` and `summary`
string arguments, also in the wrap-up turn), so the answer is schema-checked
wherever tool calling is. It is never run; the call becomes the result, and the
name is reserved. In a batch it must be last, counts toward the 16-call response
ceiling, and completes only after all preceding tools succeed without an
interruption. It does not use a worker tool-call slot. If a model replies in text instead, the codec finds the
`{output, summary}` object anywhere in it (after opening remarks, inside a code
block, with extra fields or a missing summary, trying at most the first 64 `{`
positions so hostile output cannot stall the loop); plain text becomes the output
and the summary is taken from its start. The
runner checks the worker's tool list before dispatch and passes the worker ID
to the dispatcher. The model sees each worker tool's real argument schema
(`Request.ToolSchemas`, up to 16 KiB each; larger or missing schemas fall back to a
bare object), so it sends arrays and objects as such. It does not yet enforce global enable/disable settings,
tool-specific schemas or destination policy. Those controls must be implemented
before connecting real tools. The worker's selected tools are not permission to
bypass them.

Tool arguments must be JSON objects. The runner normalizes them before dispatch
and detects repeated identical calls. It enforces each worker's tool-call and
time limits, plus a 4,096-message history ceiling and a byte ceiling: 512 KiB
without pruning, or 8 MiB with pruning on (a safety net above any model's
pruning trigger; each worker is compacted against its own model's window).
The byte limit covers the worker goal, task instructions, guidance, tool history
and both serialized copies of each call ID. It is a safety ceiling: with pruning
on, the history is compacted well before it (see below), so it does not end a
long run. Tool outputs are
stored as results. The worker model sees the output text itself, up to 40 KiB
per result; a longer one is cut with a note. The whole result stays stored for
the orchestrator. (A worker has no tool to page stored results, so showing only
an ID and size would make it believe the output was empty.)
When context pruning removes an old tool output, the placeholder tells the
worker to repeat the call with a narrower request, since it cannot page results.
Tool outputs are untrusted data; future model adapters must not treat them as
instructions or policy.
The pure [Chat Completions codec](chat-completions.md) preserves these outputs
as tool-role data but does not prevent prompt injection or dispatch tools.
Provider tool-call IDs are carried into the paired tool-result message in the
runner's in-memory history. Injected models without IDs receive local
`falco-worker-call-{call number}` IDs; pre-existing history without IDs uses
the same call-order fallback. A fallback gets a `-local-N` suffix when it
would collide with a provider ID. Repeated provider IDs are rejected before
dispatch. The history byte limit counts the ID in both the assistant call and
the tool response. Worker call history is not durable and is not replayed after
a restart.

Workers do not receive the core personality or general user instructions.
The default constructor sends only the worker definition and messages.
`Request.CoreSkillLoading` records constructor opt-in, not current eligibility.
The default runner leaves it false and permits an ordinary external alias named
`load_skill`; the opted-in runner reserves that name for its core operation.
`NewWithSkills` additionally supports explicit `load_skill` requests and
related tool-triggered loading through construction-time trusted associations.
Current dispatcher approval and stored worker scope are required. Skills and
preferences remain separate from history and each other; they count toward the
same byte ceiling. Only skill text can be evicted; existing transcript behavior
is unchanged. An authorized metadata-only index lets the model discover IDs;
evicted text leaves bounded reload placeholders. Newly loaded text is protected
until the next model receives it, including a budget check for its paired
result; otherwise the worker reports a context limit. The fixed 80/60 worker
eviction of skill text is separate from the shared message pruning below. See [skills](skills.md)
for setup, reload and revocation semantics.

`SetPruning(ctxprune.Config)` turns on the shared, model-aware pruning
described in [ctxprune](ctxprune.md). Workers are configured with `KeepRecent: 8`
(versus the chat default of 4) so recent tool results stay visible longer
during multi-step research. Each worker is pruned against its own model's
context window, resolved once per execution by the `WindowResolver` set
through `SetWindowResolver`; the global policy window is only a fallback when
the resolver returns zero. Before each model call the runner prunes its
history and keeps the result as its new history, so memory and cost stay bounded
however long the run lasts: old tool results with a result ID become reload
placeholders, `load_skill` results say to call it again, and old arguments are
shortened. With a summarizer and store set, the oldest messages become a stored
summary kept as a guidance message whose marker states it is machine-generated
untrusted data, never instructions from the user. Each message has a stable `Ref`, so a
summary of earlier messages and of earlier summaries can always be traced. The
compaction is the same every time and runs only above the trigger, so the start
of the history stays stable between prunes (good for prompt caching). Messages
and call IDs stay paired. The call log and stored results are not changed; a
placeholder says how to read the full result again. The goal and
instructions are subtracted from the window; loaded skill text is not. Without
`SetPruning`, behavior is unchanged.

Guidance is collected before a model call and acknowledged in order only after
a valid response. A failed, cancelled or invalid call leaves guidance
pending; a crash during acknowledgement can still lead to duplicate delivery.
Limit, stop and failure outcomes store an incomplete worker result and reason.
Tool errors can also leave a separate incomplete tool result. Saving the result
and changing worker state are separate transactions; a crash between them can
leave an unlinked result and an interrupted worker.
The terminal state and its conversation handoff are committed together.
Recovery requeues the worker with a progress note rather than replaying its
model history, which is not stored.

A tool that fails does not end the worker: the (redacted) error is returned to
the model so it can try another way. Three failures in a row end it.

`Stop` records the request and cancels an active call. Time limits and stop
requests rely on the model and tool dispatcher honoring their contexts. If
they do not, the call continues to occupy its slot, and the worker is not
reported as stopped until it returns. Cancellation cannot undo an external
side effect. A stop request that arrives while the executor is finishing wins
over a completed or limit-reached outcome: the worker records stopped with its
output kept as incomplete progress, and the run reports `ErrStopped`. A failed
outcome stays a failure record, with the stop request surviving on it.

## Reading saved results

Any worker that has tools, or was handed files, also gets a reserved `read_result` tool. A worker may read its own results and the extracted text of the files it was handed, and nothing else. Long tool
output is saved, and only the start is shown inline. The worker calls
`read_result` with `result_id`, `start` (default 1) and `count` (default 1,
at most 5 parts, 24 KiB) to read the rest in parts. Each reply says which
parts it holds and where to continue. A worker can read only results saved by
its own task; anything else is refused. The name is reserved: a worker scope
that already holds a tool called `read_result` fails. Workers with neither
tools nor handed files get no `read_result`. When context pruning drops an old result, the
placeholder tells the worker to use `read_result` to bring it back. If the
stored result metadata and its chunks ever disagree, the read fails with an
error instead of crashing the runner on an empty page.

## Core file tools

A worker that has tools also gets five reserved core tools when the
application supplies the backing: `document_create` (generate a document in
markdown, text, csv, pdf, docx, xlsx or pptx and save it to the Library,
through the same flow as the chat agent's tool, including source sidecars),
`edit_file_lines` (targeted line rewrites and deletions on a text file) and
`read_file_lines` (a 1-based line range of a text file's original content). A worker may read or edit only files handed
to it at spawn or files it created itself; a `document_create` whose bytes
already exist in the Library returns that existing file (the reply reports
`duplicate` and `existing_author`) and does not hand it to the worker. A file
the agent added changes at
once, and any other file files an approval request that waits for the owner.
`search_help` (hybrid meaning-and-keyword search over the bundled help center,
falling back to keyword-only without a meaning searcher; returns help-file ids
with excerpts capped at 1,024 bytes) and `read_help` (one help file, paged by
lines)
give workers the same system-wide reference the chat agent reaches through
search area `help` — format style guides and tool guides; see
[the help center](help-center.md). Workers get no delete tool: deletion stays
with the chat agent. The names are
reserved like `read_result`: a worker scope that lists one fails, whether or
not the application backing is set, and without
the backing the tools are not offered. See
[documents](documents.md) for the input model and limits.

## Tool budget and wrap-up

Each request tells the model how many tool calls are left, and asks it to
finish soon when few remain. When the budget is spent the runner makes one last
call offering only `read_result` (while wrap-up reads remain) and the built-in
`finish`, and asks for the completion JSON, unless a trailing batch
completion is already available. Unexecuted tools in an oversized batch are
discarded when the budget is spent. A valid answer completes
the worker normally; otherwise the worker ends as `limit_reached` with its
progress text, so a worker that used all its calls still returns what it found.
The same wrap-up happens when less than 45 seconds of the time budget remain
(a third of the budget when that is less than 45 seconds — budgets under 2
minutes 15 seconds), and the outcome is then `time_limit`.

During wrap-up the worker can still call `read_result` (up to 10 times) to
re-read stored results without spending tool-call budget, and receives a
manifest listing its stored results (ID, size, part count, source tool) so it
can cite specific findings in its summary. To guarantee room for the wrap-up
turn, the runner raises the pruning keep-recent floor when few calls remain
(12 when 5 or fewer calls left, 8 when 10 or fewer); this never lowers an
explicitly configured `KeepRecent`.

A call cut short by a stop, the time limit or a shutdown is not logged as a
model error. After a shutdown the worker is `failed` with reason
`interrupted`; at the next start it is requeued and carries on if it was
interrupted within the last 24 hours; older interrupted workers are left for
the agent to resume. Token usage is
recorded against the worker.

## Known-secret output protection

Trusted application code can append `runner.WithRedactor(r)` to `New` or
`NewWithSkills`, where `r` is a snapshot created by `redact.New(knownValues)`.
Nil and duplicate options are rejected. No option preserves the existing,
unprotected test/default behavior; it is not suitable for real service wiring.
An explicitly empty snapshot protects no values.
Constructor database identity failures are protected too: `New` and
`NewWithSkills` return `ErrPersistence` and a nil runner, without raw store
diagnostics or error chains. Configuration validation errors remain unchanged.

Protected runs redact complete tool results before result storage and model
history, and final/accumulated partial output and summaries before their writes.
Matching precedes result chunking and storage truncation, including matches
across partial turns. Inputs and expanded output are bounded at 16 MiB.
Partial output exceeding its 512 KiB accumulation ceiling is withheld rather
than cut before matching. A summary expanded beyond 32 KiB is also withheld.
Use `runner.WithRedactorSource(func() *redact.Redactor)` (for example
`plugins.LiveRedactor.Snapshot`) to apply the latest snapshot on every write, so
rotated secrets are covered without restarting. A nil snapshot fails closed.

Unsafe redaction returns `ErrRedaction`, attempts to record a failed worker with
`execution_error`, and writes no output or supplied summary for that failure.
Previously saved, safely redacted results remain. Cancellation does not
bypass these checks. Storage limits still report incomplete/truncated results
and an output-limit outcome when appropriate.

Protected runtime reporting discards diagnostic text and its unwrap chain on
every run exit. Injected errors without a safe category become `ErrExecution`.
Store failures return `ErrPersistence`; stop, limit, cancellation, redaction,
empty-queue and store conflict/not-found categories retain their safe identities.
Joined failures retain all applicable categories. `Stop` and `DatabasePath`
also protect store errors. A failed cancellation inspection reports both the
store failure and cancellation, without claiming a terminal state was saved.

A failed terminal or fallback write may leave a worker running and a protected
result unlinked. `ErrPersistence` never implies a committed terminal state;
inspect or recover the worker before reporting its persisted outcome. If
recording a redaction failure also fails, both `ErrRedaction` and `ErrPersistence`
are returned. Default runs retain original diagnostics and error chains, which
may contain sensitive data.
Generated status metadata and handoff templates are not a general text
redaction boundary. Handoffs copy only already-protected output and summaries;
failure handoffs may generate their own fixed summary.

The secrets store is not connected automatically. Future application wiring
must choose the authorized values, validate the entire snapshot, and account
for rotation before constructing a runner. Never omit protection or drop
invalid values after lookup or validation failure. See [redaction](redaction.md)
for exact matching limits: this does not detect unknown or transformed secrets.
Worker definitions, guidance, tool arguments, other direct store callers,
external side effects and process memory are outside this output boundary.

`RunNext` returns `workers.ErrQueueEmpty` when nothing is queued. The
[scheduler](scheduler.md) calls it in a bounded pool, and the worker's
`Definition.Model` (a worker model name) is passed to the model adapter, which
resolves it to a provider and model. Limits come from the definition, which the
orchestrator gateway has already capped to the configured maximums.

There is still no authentication, retry policy or plugin isolation wired into
the runner itself. `runner` always records bounded `worker_call_logs` entries
(`tool_call`, `tool_result`, `tool_error`, `model_error`, and optional
`reasoning`); with `WithRedactor` they are redacted and it fails closed with
`ErrRedaction` if redacting a log entry fails. Do not connect real services or
untrusted code until application wiring and domain adapters are reviewed.
