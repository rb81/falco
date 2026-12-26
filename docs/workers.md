# Worker storage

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

The worker store records definitions, state changes and guidance in SQLite.
It does not itself run workers, enforce permissions or provide an interface.
The separate [worker executor](runner.md) is wired into the application with
the real model resolver, tool dispatcher and redactor (`internal/app`); its
injected interfaces still allow test doubles.

Each definition has a goal, instructions, model, selected tools, up to 8
handed files (attachments), a tool-call limit and a time limit. Callers must
supply the limits; the application defaults are 20 tool calls and 600 seconds
(`appconfig.DefaultRuntimeSettings`), applied by the orchestrator gateway
when a spawn omits them. The store rejects values above 1,000 calls or
86,400 seconds. The store does not measure usage; the executor enforces
the configured limits when its injected calls honor cancellation.

Workers start queued. `ClaimNext` atomically claims the oldest queued worker;
the executor must not run a worker without claiming it. A queued stop takes
effect immediately. For a running worker, `RequestStop` sets a flag; the
worker remains running until the executor actually stops it and records the
stopped state. A pending stop takes precedence over completion and over a
limit-reached record, which conflict while it stands; a failure record stays
possible and the flag survives it. Once set, the flag is never cleared.
Finished workers cannot be restarted or changed.

Completion requires a summary and a complete stored result belonging to that
worker. Failed, limited and stopped workers may link to their own partial
result. This storage layer cannot create partial results for a crashed
executor. Lifecycle events in `worker_events` contain reason codes, not model
or tool logs. `AppendCallLog` and `CallLogs` persist and page bounded
(`MaxCallLogDetailBytes` = 8,192 bytes) `worker_call_logs` entries classified as
`tool_call`, `tool_result`, `tool_error`, `model_error`, or `reasoning`.

Guidance uses the shared [message inbox](inbox.md), with at most 1,000 pending
messages per worker.
The executor reads it before a model call and acknowledges each message in
order after a valid response. A crash between delivery and acknowledgement
can cause a message to be delivered again; exactly-once delivery is not
guaranteed.

At startup, `Recover` requeues workers that were running, plus workers that
failed as `interrupted` in the last 24 hours (a graceful shutdown ends the
running worker that way). Each gets a progress note built from its last tool
calls and results, plus the worker's latest context summary (its own notes on
older work), so the next run knows what was already done, and a handoff — a
JSON notification delivered to the origin conversation's inbox — so the
conversation's agent is told. Queued workers and unacknowledged
guidance remain stored.
Call it only after establishing exclusive ownership of the application:
calling it while another executor is active would incorrectly fail its work.
There is no ownership lock. The [scheduler](scheduler.md) calls it once at
startup before it runs any worker.

Workers spawned by a conversation are bound to it when created. A terminal
transition also records a durable handoff in the same transaction. This
includes queued stops. A requeued (recovered) worker also records a handoff,
which is replaced when it finishes again.

`Resume` requeues a `limit_reached` worker, or one that failed as
`interrupted`, with the same progress note. A worker with a pending stop
request conflicts instead: a resume never erases a stop. The orchestrator's
`resume` tool (and `POST /api/workers/{id}/resume`) raises the limits first,
never above the configured maximums. The store applies the same ceilings as at creation
(1,000 calls, 86,400 seconds) to the limits `Resume` writes, whatever a direct
caller passes.
Older workers and workers created directly without a conversation have no
destination and do not produce handoffs.

The handoff contains the worker ID, state, reason, summary and available
result metadata. When sibling workers are still queued or running for the
same conversation, the handoff also records their count
(`other_workers_running`) and the hint tells the conversation it can reply
now or wait for the remaining results. Summaries over 1,024 bytes are shortened at a UTF-8 boundary
and marked; the full summary remains in worker storage, subject to the
inspection tool's output limit. A result fitting in one
chunk and the 8,192-byte encoded inbox message is included inline; otherwise
the result ID, size, chunk count and incomplete/truncated flags support
search and paging. The result ID is included even for inline output. Summaries
and outputs are untrusted worker content, not instructions.

Chat search and embedding do not add worker tools. Workers retain only their
existing explicitly granted retrieval and attachment access.

The handoff waits durably if the conversation's 1,000-message inbox is full.
Moving it into the inbox and recording the move are atomic. Worker completions
do not interrupt an in-progress conversation run: they are delivered on the
next run, which the [scheduler](scheduler.md) `Waker` starts after the current
one ends. User and system messages still interrupt immediately, so the owner
can always break in. `Store.Origin` finds a worker's conversation. If the context cannot accommodate pending messages, the run
fails without acknowledging them and needs application intervention.

`Store.CallLogs` pages a worker's call log. The orchestrator reads it through
its `logs` tool (see [orchestrator](orchestrator.md)), which bounds and
redacts the entries. The stored model name is the worker preset name chosen at
spawn, or empty when the worker role applies.

Goals, instructions, guidance, summaries and outputs are stored as plain text.
The store itself applies no access control or redaction. In the wired
application the runner redacts known secrets from outputs and summaries
before they are stored (see [runner](runner.md)); goals, instructions and
guidance are not redacted. Do not use this component to store credentials.
