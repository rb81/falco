# Orchestrator operations

The internal gateway gives a future orchestrator access to worker and result
operations. It does not contain a model loop, scheduler, UI or network
integration. Tests exercise it with the existing worker runner and test
doubles.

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
