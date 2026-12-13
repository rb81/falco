<!-- Describes storage and security boundaries for editable agent text. -->
# Agent instructions

`internal/instructions` stores two editable text values in the shared SQLite
database: personality and general instructions. Each value is limited to 16 KiB
of UTF-8 text. Invalid UTF-8, NUL bytes and oversized values are rejected,
never truncated. Empty text is allowed and clears that value.

The store is storage only. The orchestrator loads both fields and passes them
as separate request data, apart from conversation and tool messages. The
values are user configuration, not policy: they cannot approve or authorize
tools, override fixed policy, or change permissions. Workers do not receive
personality or general instructions.

Create a store with `instructions.New(db)` using a database opened through
`storage.Open`. `Get` returns both values; `SetPersonality` and
`SetGeneralInstructions` update one value each, so concurrent edits to
different fields do not overwrite each other. The database and its lifetime
remain caller-owned.

`GetProfile` and `SetProfile` store the agent's name (80 bytes at most) and
description (500 bytes at most) together, with the same text rules. See [storage](storage.md) for migration and rollback
behavior.
