<!-- Describes storage and security boundaries for editable agent text. -->
# Agent instructions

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
different fields do not overwrite each other. `SaveAll` validates and saves
both texts, the profile and the timezone with location in one transaction, so
the settings page's single save changes everything or nothing. A value that
fails validation, or a write that fails before the commit, rolls back and
leaves every value unchanged; only a failure of the commit itself leaves the
outcome uncertain, as with any database commit. The database and its lifetime
remain caller-owned.

`GetProfile` and `SetProfile` store the agent's name (80 bytes at most) and
description (500 bytes at most) together, with the same text rules.

`GetContext` and `SetContext` store the user's timezone (an IANA name such as
`Europe/London`, empty meaning UTC) and a short single-line location (200 bytes
at most). Both are edited on the Agent tab of Settings, which offers the
browser's zone as the starting value.

The `internal/nowctx` package builds the date/time/location note; the app
appends the assistant's and user's names, `inference` rebuilds the note on
every model call (the clock is read per call, so it is never stale), and the
codec (`internal/chatcompletions`) sends it as a `current_context` message to
the orchestrator and every worker. The location is treated as data and cannot
contain line breaks. See [storage](storage.md) for migration and rollback
behavior.

Scheduled sends use the saved time zone when no zone is supplied, defaulting
to UTC only when the setting is empty.

## Voice layer

While a message is sent in voice mode, a fixed core text — `voice.Instruction`,
or `voice.InstructionFor(tags)` when the chosen voice declares expression
tags — is added for the chat agent only, after the user instruction texts. It
is not user-editable, never reaches workers and cannot override policy. See
[voice](voice.md).

## Workspace instructions

A [workspace](workspaces.md) adds a third text for the conversations in it. It
is layered after the general instructions — fixed policy, current context,
personality, general instructions, then workspace instructions — making it the
last user-editable text; core-written voice, autopilot and notice messages and
memory suggestions can follow it. It follows the same rules (16 KiB, valid
UTF-8, no NUL, never truncated) and is user configuration: it cannot approve
tools or widen permissions. It is sent as its own labelled message and counted
in the context budget like the other instruction text. Alongside it the loop
sends a core-written developer note naming the workspace the chat operates in
(name and id), or that the chat is in no workspace; that note is fixed core
text, not user configuration. The system-owned Back Office workspace carries a
seeded notice as its instructions. Its core note also states that the user
cannot see the chat — a reply there is never shown, sent or announced to
anyone, so `message_user` or a channel send is the only way to reach the
user — and asks the model to keep runtime work brief and skip presentation
cards and progress reports (see
[workspaces](workspaces.md#the-back-office-workspace)).
