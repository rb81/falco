# Worker storage

The worker store records definitions, state changes and guidance in SQLite.
It does not itself run workers, enforce permissions or provide an interface.
The separate [worker executor](runner.md) currently uses test doubles only.

Each definition has a goal, instructions, model, selected tools, tool-call
limit and time limit. Callers must supply the limits: the planned defaults
are 20 tool calls and 600 seconds. The store rejects values above 1,000 calls
or 86,400 seconds. The store does not measure usage; the executor enforces
the configured limits when its injected calls honor cancellation.

Workers start queued. `ClaimNext` atomically claims the oldest queued worker;
the executor must not run a worker without claiming it. A queued stop takes
effect immediately. For a running worker, `RequestStop` sets a flag; the
worker remains running until the executor actually stops it and records the
stopped state. A pending stop takes precedence over completion. Finished
workers cannot be restarted or changed.

Completion requires a summary and a complete stored result belonging to that
worker. Failed, limited and stopped workers may link to their own partial
result. This storage layer cannot create partial results for a crashed
executor. Error events contain reason codes, not model or tool logs.

Guidance uses the shared [message inbox](inbox.md), with at most 1,000 pending
messages per worker.
The executor reads it before a model call and acknowledges each message in
order after a valid response. A crash between delivery and acknowledgement
can cause a message to be delivered again; exactly-once delivery is not
guaranteed.

At startup, `Recover` marks previously running workers as failed with reason
`interrupted`. Queued workers and unacknowledged guidance remain stored.
Call it only after establishing exclusive ownership of the application:
calling it while another executor is active would incorrectly fail its work.
There is no ownership lock or scheduler yet.

Goals, instructions, guidance, summaries and outputs are stored as plain text.
There is no access-control layer or automatic secret redaction yet. Do not
use this component to store credentials.
