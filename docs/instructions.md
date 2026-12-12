<!-- Describes storage and security boundaries for editable agent text. -->
# Agent instructions

`internal/instructions` stores two editable text values in the shared SQLite
database: personality and general instructions. Each value is limited to 16 KiB
of UTF-8 text. Invalid UTF-8, NUL bytes and oversized values are rejected,
never truncated. Empty text is allowed and clears that value.

The package is storage only. These values are data, not policy: they cannot
approve or authorize tools, override fixed policy, or change permissions. The
package does not load them into a prompt or pass them to workers. In particular,
workers do not inherit personality text. Application integrations must keep
these fields separate from fixed policy and make any future role-specific use
explicit.

Create a store with `instructions.New(db)` using a database opened through
`storage.Open`. `Get` returns both values; `SetPersonality` and
`SetGeneralInstructions` update one value each, so concurrent edits to
different fields do not overwrite each other. The database and its lifetime
remain caller-owned. See [storage](storage.md) for migration and rollback
behavior.
