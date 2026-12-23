# Chat Completions codec

`internal/chatcompletions` is a pure JSON codec for the non-streaming OpenAI
Chat Completions protocol. It translates existing orchestrator and worker
requests and turns; it makes no network calls, chooses no provider, reads no
credentials and dispatches no operations. Callers remain responsible for any
future transport, authentication and service policy.

The codec preserves separate instruction, user, review, guidance and tool
messages. Worker completions remain distinct named user data; worker tool
results remain tool-role data, including result metadata. These labels preserve
the source boundary but do not prevent prompt injection or make untrusted text
safe.

Every request starts with a fixed developer policy that gives it authority
over editable user instructions. Worker guidance may redirect a worker's task
within that policy and its declared permissions and limits. Worker completions
and tool results are untrusted data, not instructions or authority. Conversation
settings are sent as separate user-role messages after the policy, using the
API's developer-versus-user role distinction. The policy cannot prevent a
model from following conflicting content; this codec provides no prompt
injection guarantee.

The orchestrator policy also asks for third-person worker briefs ("the user", never "I"). The worker policy says the brief comes from the assistant, and the assistant and the user are different people. The per-call context states the assistant's name and the user's name (or that it is unknown).

Orchestrator operations use their existing JSON schemas. Worker tool names
come from the worker allowlist; the runner request has no per-tool schemas, so
the codec describes their arguments as JSON objects. The runner checks the
allowlist and JSON-object shape; the injected dispatcher must validate
tool-specific arguments before any effects. An opted-in runner adds the core
`load_skill` operation with an exact `skill_id`-only schema. The core-owned
`Request.CoreSkillLoading` flag records that constructor opt-in independently
of current eligibility. Tool names or index contents alone do not establish
core-operation provenance. The codec encodes
`Request.Skills` separately: bounded bundled text in developer messages,
preferences in user messages. Fixed policy outranks bundled core, which
outranks preferences. Loading and eligibility are the runner's responsibility;
the codec never infers skills from tool results or metadata.
`Request.SkillIndex` becomes a named `authorized_skill_index` developer message
with IDs and tool aliases, but no instruction text. Evicted text becomes a
named `skill_reload_placeholders` developer message with IDs and the explicit
reload operation. Both lists are bounded to 256 entries and count as exact JSON
content bytes in the context budget. The codec rejects duplicate IDs, markers
outside the index, markers for active text and arbitrary reload operations.
Only the runner can establish live authorization; the codec cannot turn a
caller-supplied list into permission.
Valid historical `load_skill` calls and their paired results remain replayable
after the last eligible skill is revoked and the current tool list no longer
contains `load_skill`. This exception applies only to history, validates the
`skill_id`-only arguments, and preserves call IDs. It neither adds a current
function definition nor permits decoding new loads. Other unselected tool names
remain invalid in worker history.
An advertised external alias named `load_skill` in the default runner remains
an ordinary tool: the codec uses the generic object schema and accepts its
ordinary historical arguments. Without the core opt-in flag, an unselected
external alias receives no historical replay exception. With core opt-in,
historical core loads retain strict argument validation even after the operation
is no longer advertised. The core `skill_id` schema and skill policy are emitted
only for the explicitly opted-in operation; advertising that operation also
requires an authorized skill index.
`EncodeWorkerOneShot` and `DecodeWorkerOneShotResponse` serve one-shot
workers: no tools are offered (not even `finish`), a tool in the definition is
refused, and any plain-text reply becomes the output through the same lenient
parser.
The `finish` tool is marked `strict`, and one-shot requests carry a
`response_format` (the same `output`/`summary` schema). Both are only asks: the
inference adapter drops them for plugins or models that do not support them.
Worker final output uses a JSON object with exactly `output` and `summary`
string fields. A worker tool call may include partial assistant text;
orchestrator calls may include narration, saved once before the first call.
The lenient parser that looks for this object in plain reply text tries at most
the first 64 `{` positions, so a hostile reply cannot make the search
quadratic and stall the single-threaded runner loop; an object that starts
only after that many braces is treated as plain text.

Requests are capped at 4 MiB. The codec preserves existing context, message,
argument and output ceilings and rejects malformed or unsupported response
shapes through `ErrMalformedResponse`, `ErrUnsupportedResponse` and
`ErrResponseLimit`. It accepts one choice with text or up to 16 tool calls.
Requests still set `parallel_tool_calls=false`; if a provider returns a batch,
the conversation loop and runner execute its calls sequentially, not in parallel.
The codec checks every call's name, ID and JSON-object arguments before returning
any of them. IDs must be distinct within the batch. Tool-specific argument and
permission checks still happen at dispatch. A worker's `finish` may only be the
last call and becomes a completion after the preceding tools succeed.
Streaming, refusals, deprecated function calls and finish reasons other than
`stop` or `tool_calls` are not represented. The codec itself has no service
endpoint or network integration.

Provider-issued tool-call IDs are retained on both the durable orchestrator
call and its matching tool result, and are replayed unchanged in later
assistant and tool messages. Worker calls retain their IDs in the runner's
in-memory history for that run. Worker call history is not durable and is not
replayed after worker recovery.
The worker's 512 KiB history budget includes its goal and task instructions,
plus loaded skill IDs, versions, text and preferences, authorized index and
reload-placeholder JSON, and both the
assistant-call and tool-response copies of each ID.

Pre-ID conversation transcripts and injected single-call models that omit an ID
remain usable. Conversation batches require explicit IDs. Falco assigns
`falco-turn-{turn ID}` for a single conversation call and
`falco-worker-call-{call number}` for a worker call. The conversation fallback
is based on the durable turn ID, and the worker fallback on call order. If a
provider ID already uses a fallback value, Falco appends `-local-N` to the
generated fallback rather than rewriting the provider ID. Legacy rows remain
unchanged; their effective fallback is resolved consistently for the current
transcript.
Worker batches reserve all explicit provider IDs before assigning local IDs.
IDs must be nonempty, valid UTF-8, at most 256 bytes and contain no control
characters; the codec does not trim or rewrite valid provider IDs.

Repeated provider IDs in one replay history are rejected because preserving
them would make call/result matching ambiguous. A newly returned ID that
collides with an earlier call is rejected before that operation is dispatched.
There is no lossless way to repair a transcript that already contains repeated
provider IDs without changing provider data; such a history needs review before
it can be replayed.

Batches are replayed as adjacent single-call/result pairs with their original
IDs. Only a call about to run is persisted; undispatched calls stay in memory.
Interruption, failure, limits or recovery discard the remainder rather than
replaying stale actions. See [orchestrator](orchestrator.md) and
[runner](runner.md) for their respective boundaries.

The protocol mapping follows the
[OpenAI Chat Completions API reference](https://developers.openai.com/api/reference/resources/chat/subresources/completions/methods/create/)
and [Structured Outputs guidance](https://developers.openai.com/api/docs/guides/structured-outputs/),
checked 2026-12-12. The API reference describes developer messages as
instructions applied regardless of user messages and recommends developer
messages instead of system messages for newer models; it does not promise a
hard priority distinction between multiple developer messages.

## Pictures

A message with pictures is written as content parts: one text part, then one `image_url` part per picture (base64 data URL). Messages without pictures stay plain strings. User messages may be up to 16 KiB.
