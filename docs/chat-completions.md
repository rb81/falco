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

Orchestrator operations use their existing JSON schemas. Worker tool names
come from the worker allowlist; the runner request has no per-tool schemas, so
the codec describes their arguments as JSON objects. The runner checks the
allowlist and JSON-object shape; the injected dispatcher must validate
tool-specific arguments before any effects.
Worker final output uses a JSON object with exactly `output` and `summary`
string fields. A worker tool call may include partial assistant text; an
orchestrator tool call may not, because its turn type has no such field.

Requests are capped at 4 MiB. The codec preserves existing context, message,
argument and output ceilings and rejects malformed or unsupported response
shapes through `ErrMalformedResponse`, `ErrUnsupportedResponse` and
`ErrResponseLimit`. It accepts one choice and one tool call at most; streaming,
refusals, deprecated function calls and non-stop finish reasons are not
represented. The codec itself has no service endpoint or network integration.

Internal history does not store provider-issued tool-call IDs. The codec
therefore creates local IDs to pair each assistant call with its tool result
within a request. This has not been tested against compatible servers that
require the original provider IDs in later requests. No persistence or schema
migration is included.

The protocol mapping follows the
[OpenAI Chat Completions API reference](https://developers.openai.com/api/reference/resources/chat/subresources/completions/methods/create/)
and [Structured Outputs guidance](https://developers.openai.com/api/docs/guides/structured-outputs/),
checked 2026-12-12. The API reference describes developer messages as
instructions applied regardless of user messages and recommends developer
messages instead of system messages for newer models; it does not promise a
hard priority distinction between multiple developer messages.
