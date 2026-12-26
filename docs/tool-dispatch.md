# Worker tool dispatcher

`internal/tooldispatch` is an internal foundation implementing `runner.Tools`.
It has no network or plugin integration. Construct it with a worker store, a
trusted executor and trusted bindings from each model-visible name to one exact
`toolpolicy.Tool`. Duplicate model names and multiple aliases for the same
server and tool name are rejected, even when the versions differ. The
configuration is copied at construction. `Bind` adds or replaces one binding
later (for example a new tool version); it grants no approval and waits for
in-flight calls, like `Approve` and `Revoke`.

Bindings and discovery do not grant permission. The trusted application must
explicitly call `Approve` with the exact server instance ID, tool name, version
and complete definition bytes. New dispatchers start with no approvals.
For each call, the dispatcher checks its private policy and reads the worker
from the store. The worker must be running, have no stop request, and have the
exact model-visible name in its stored scope. Missing workers, store errors,
unknown names, invalid identities and absent approvals never invoke the executor.
The executor receives copies of the bound tool and arguments, not an identity
chosen by the model.

`Matches` checks an exact current binding without granting access.
`CallWith` runs trusted preparation after approval and worker scope checks,
under the invocation guard; a preparation error prevents execution.
`WithAuthorized` and `WithAuthorizedNames` apply those same checks and guard to
core work without invoking an external tool. The worker runner uses these
methods for [on-demand skills](skills.md), including skill-bearing inference.
Index and reload-placeholder exposure use the same inference guard even when
no core text is active.
Callbacks must not re-enter the dispatcher. Approval removal waits for core
work as well as tool execution; these methods do not change the snapshot
limitations of worker state.

Arguments must be a nonempty, valid UTF-8 JSON object, including any surrounding
JSON whitespace, of at most 32 KiB. Invalid or oversized arguments return
`ErrInvalidArgs` without invoking the executor. Construction also rejects more
than 4096 bindings and names over 256 bytes; `WithAuthorizedNames` accepts at
most 4096 names. The dispatcher passes the input bytes through unchanged unless
the repair applies: a top-level argument that the tool's schema declares as an
array or object but the model sent as a string holding that JSON is unwrapped
before execution, and the whole arguments object is then re-serialized (key
order and whitespace may change; if the result would exceed 32 KiB, the
original bytes are kept). Tool-specific schema validation remains the
executor's responsibility.

The dispatcher holds a shared guard throughout each executor invocation.
`Revoke`, `RevokeTool` and `RevokeServer` take the exclusive guard: they wait
for earlier calls to return, and later calls are denied until explicitly
reapproved. Once a policy change is waiting, new calls cannot overtake it.
Calls waiting for admission return when their contexts are cancelled or expire;
this does not cancel the policy change or an earlier invocation. Different
admitted calls may run concurrently. All dispatch and revocation for a
server must use the same dispatcher instance; separate instances have
separate approvals and guards. Retire and drain an old instance when replacing
it. An executor must not re-enter its own dispatcher; this can deadlock. A
stuck executor also delays revocation indefinitely, even if its context is
cancelled. Cancellation cannot undo a side effect.

Worker state is a database snapshot checked before invocation, not a lock held
against concurrent store transitions. A stop or terminal transition can race
after the check; use the same runner for stop requests and cooperative
cancellation. This does not guarantee that a stop prevents an already starting
or in-flight side effect. Store access and worker IDs are not authenticated, and
the dispatcher does not prove that the caller owns the worker.

Approvals and bindings are in memory and are not restored on restart. Trusted
configuration must assign instance identities and supply complete, stable
definitions; this code does not authenticate a server or verify that the
executor actually invokes that server and definition. It does not validate tool
arguments against schemas, authorize destinations, isolate plugins, audit calls,
or redact output. The executor and the caller that grants approvals are trusted.
These missing controls need design and review before connecting real services.
See [tool policy](tool-policy.md) for exact matching and input limits.
