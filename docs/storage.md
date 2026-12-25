<!-- Describes shared SQLite storage and migrations. -->
# SQLite storage

The shared storage package opens the SQLite database and applies migrations.
Worker result metadata is stored there, while result text is kept in the
content store; see [results](results.md) and [content](content.md).

Each result belongs to a task and records its source tool, creation time,
stored byte count, chunk count and completion state. Text is split into
bounded UTF-8 chunks, preferring line boundaries. Limits are configured by the
caller in bytes, not tokens. Output exceeding the configured maximum is
truncated and marked both truncated and incomplete. The caller can also mark
an output incomplete or report truncation performed before storage. Hard
ceilings are 16 MiB per result, 64 KiB per chunk and 8,192 chunks per result;
exceeding the chunk count returns an error without saving a partial record.

`Info` returns metadata; `Read` retrieves numbered chunks; `Search` matches
literal keyword terms using SQLite FTS5. Search results and reads are limited
to 100 chunks per call and support paging. `results` is an internal package;
the content store provides keyword indexing, and the embedding service adds
meaning search in the background. Conversation transcript search is described
in the [message inbox](inbox.md).

The shared storage package opens the database and applies migrations
atomically. Version 25 adds `voice_prefs` (one row of voice choices); version 40 adds `plugin_records` (see [plugin records](plugin-records.md#storage)); version 39 adds `agent_thoughts` and `thought_prefs` (see [orchestrator](orchestrator.md#agent-thoughts)); version 2 adds worker records; version 3 moves worker guidance to
the shared [message inbox](inbox.md); version 4 adds ordered conversation
turns and run state. Version 5 adds authentication and skills tables and
advances existing version 4 databases on open. The version 5 migration runs
once and adopts complete, recognized standalone auth and version-1 skills
tables without replacing their records, including standalone skills databases
with `user_version` 0 or 1. It rejects future versions, incomplete or changed
auth/skills definitions and broken skill preference references. On later opens,
version 5 and later validate these tables rather than recreating missing ones.
Version 6 indexes existing conversation turns and keeps the index synchronized
with inserts, updates and deletes. Version 7 adds bounded, user-editable agent
[personality and general-instruction text](instructions.md), and later opens
validate its table rather than recreating it if missing. Version 8 adds worker
origins and a durable handoff queue without changing existing workers or inbox
history; earlier workers have no inferred origin. Later opens validate the
handoff tables. Version 9 adds durable tool-call IDs to conversation turns so
provider IDs are replayed unchanged on the paired call and tool result. Existing
turns retain an empty ID and use the codec's turn-scoped local fallback.
An existing column with an incompatible type, nullability or default is
rejected rather than adopted by name. Version 10 adds application configuration
and persistence tables (`plugins`, `plugin_instances`, `mcp_tools`, `model_roles`,
`worker_models`, `model_catalog_cache`, `runtime_settings`, and
`worker_call_logs`) and validates their definitions on subsequent opens.
Version 11 adds a `title` column to `conversations` and the one-row
`agent_profile` table (agent name and description). Version 19 adds the
channel tables `contacts` and `channel_messages` and the `timers` table, and
lets the `plugins.adapter` check accept `channel`. Contacts and messages keep
the plugin id as plain text with no foreign key, so they stay when a plugin or
instance is removed; timers are tied to their instance and are deleted with it.
Version 22 replaces `contacts` with `people`, `contact_details` and
`contact_changes` (see [contacts](contacts.md)), migrating existing rows.
Version 23 adds `workspaces` (see [workspaces](workspaces.md)) and a nullable
`conversations.workspace_id` that is set to NULL when its workspace is deleted.
Version 24 adds `artifacts` (generated images and audio kept as blobs, deleted with
their result; see [artifacts](artifacts.md)).
Version 28 adds `inputs_json` (the input types a preset takes) to `worker_model_extras`.
Version 31 adds `channel_messages.auth` (the sender checks a plugin reported; empty when unknown).

Version 30 adds `channel_messages.reply_to` (the received message a reply answers) and `inbox_messages.event` (1 for an event; see [inbox](inbox.md)).

Version 29 adds `attachments` (uploaded files; see [attachments](attachments.md)) and `worker_attachments` (the files handed to a worker).

Version 47 adds durable chat-index progress and queue tables, source-change
triggers and mail-index failure reporting. Version 48 adds per-workspace Library
link modes, defaulting existing links to `reference`. Version 49 adds
`attachment_originals`, separate from model images and PDF text. Historical files
have no original row; deleting an attachment removes it. Version 50 stores
immutable outgoing file bytes beside messages and timers. Snapshot writes share
their owner's transaction and snapshots are deleted with that owner. A
scheduled channel send also registers unknown recipients in the timer's
creation transaction, so contact details and file snapshots cannot survive a
failed timer insert. Version 51
adds worker-completion turns to the keyword and meaning chat indexes, including
a backfill for existing conversations. Version 52 adds `cards` (one stored
widget snapshot per card, deleted with its conversation) and
`agent_card_templates` (templates the chat agent saved); see [cards](cards.md).
Version 20 lets `model_roles` hold a `guardian` role, adds the message states
`quarantined` and `received` and a `verdict` column to `channel_messages`, and
adds `channel_cursors` (one saved fetch position per instance, deleted with it).
Schema matching
is deliberately conservative: equivalent but differently written definitions
may also be rejected. Migrations run in one transaction; failure leaves the
previous schema, version and records intact. This is not a general validation of
all existing shared tables or their data. See
[worker storage](workers.md) for worker lifecycle and recovery behavior.

## Driver choice

The store uses `modernc.org/sqlite`, a pure-Go driver, to avoid a C compiler
dependency in normal builds. A small local in-memory FTS5 comparison inserted
1,000 short rows in one transaction and ran 100 count queries: modernc took
3.70 ms and 4.90 ms respectively; `mattn/go-sqlite3` took 2.97 ms and
2.61 ms. This single synthetic run is not a production benchmark. Both
drivers supported the test; the latter required cgo and its `sqlite_fts5`
build tag. The package tests check the selected driver's FTS5 support and
reopening a file-backed database. Build portability beyond the tested platform
is not established.

Driver documentation: [modernc.org/sqlite](https://pkg.go.dev/modernc.org/sqlite)
and [mattn/go-sqlite3](https://github.com/mattn/go-sqlite3).

## Transactions

`storage.Open` starts every transaction by taking the write lock (`_txlock=immediate`), so concurrent writers wait (up to the busy timeout) instead of failing with "database is locked" after reading first.

Schema v32 adds the content store tables (`content_items`, `content_chunks`, `content_chunks_fts`); see [content.md](content.md). Schema v33 moves result chunks into them (copied one for one, so chunk numbers stay valid) and drops `result_chunks`.
Schema v34 adds `content_vectors` and `embed_settings` for the local [embedding layer](embeddings.md). Schema v41 added optional remote provider columns; schema v44 replaces them with `provider` (`local` or `inference`) and `provider_*` columns that name an inference plugin instance and model, drops the hardware setting, and rebuilds the index; schema v45 replaces retired local models with the current default; schema v46 adds a piece number to `content_vectors` so a chunk can hold one vector per piece.

Schema v72 adds `library_files.author` (`user` or `agent`, existing files are the user's) and `library_delete_requests`, the queue of file deletions the agent asked for. Schema v73 adds `kind`, `new_name` and `content` to it so a request can also be an edit of the user's file.

Schema v75 adds `calendar_settings.server_sends_mode`. Schema v74 adds the calendar invitation tables, all removed with their calendar: `calendar_settings` (invite switch, mail account, refresh interval, probe and refresh results), `calendar_actions` (held and finished actions), `calendar_event_cache` and `calendar_changes`. Schema v78 adds `calendar_created_events`, the event ids the calendar adapter created, which its ownership check consults when a server reply names no organizer. See [calendar](calendar.md).

Schema v70 adds `plugin_state` (`plugin_id`, `enabled`): a row exists only for a plugin the user switched off, so no row means on. The plugin store folds it into each instance's `Enabled`; the instance's own switch is never changed.

Schema v54 adds the memory bank (`memories`, `memory_versions`, `memory_settings`); see [memory.md](memory.md).
Schema v55 adds `inbox_messages.system` (1 for timer and autopilot notes).
Schema v57 adds optional `local_time` and `time_zone` to timers; existing
records keep empty values and their original UTC `run_at`.
Schema v58 adds nullable `timer_id` and `timer_run_at` to channel messages and
a unique partial index for each linked occurrence. Historical messages have
no association. Deleting a timer clears the reference rather than deleting
the message or its attachment snapshots.
Schema v59 adds the durable timer-outcome handoff. Its occurrence key prevents
duplicate notes; the timer transition and handoff, and later inbox insertion
and delivery mark, each share a transaction. It does not change existing timer
instants or message associations.
Schema v60 advances storage after enabling the files adapter. Schema v61 adds
the bounded, expiring opaque file-reference cache. Schema v62 to v65 once added managed-local file roots and cleanup jobs; schema v71 drops those tables. Schema v63 also invalidates cached file references whenever instance settings,
plugin identity/version, approved digest or network-approval flags change.
Schema v64 adds `file_target_approvals`, binding a remote files grant to its
instance, backend, approved plugin digest, canonical target and explicit
network and backend-specific confirmations. Account configuration changes
invalidate those grants, and grant insertion, update or deletion invalidates
cached file references. See [files](files.md).
Schema v66 adds a default-false acknowledgement for backends that declare
non-atomic remote mutations; existing target grants do not inherit that
consent. Schema v67 separately adds a default-false acknowledgement for
create-only remote writes; earlier endpoint grants do not enable file
creation.
Schema v68 invalidates file-account health when settings (including
secret-only updates through the plugin store), enabled state, access, plugin
identity/version, approved digest, network choices or endpoint grants change.
It clears old file checks whose configuration was not bound, preserves other
adapters' health, and validates the new invalidation triggers on later opens.
File checks record their generic result before releasing the account's
authorization lease, so a later configuration change cannot resurrect it.
Schema v69 adds one short-lived `instance_health_checks` token per account.
Only the latest started check can record health, and tokens are retired on
completion or abandonment and cascade on account deletion. File configuration
changes invalidate pending tokens. Effective tool approval, version or
definition changes invalidate both file health and tokens; unchanged syncs
and routine reloads do not. Existing file checks without these generation and
policy bindings are cleared during migration.

Schema v76 adds the To-do tables `todo_groups`, `todo_tasks` and
`todo_task_deps` (see [To-dos](todos.md)): tasks belong to their group and are
removed with it, statuses and priorities are schema-checked, overdue is derived
at read time and never stored, and `archived` is a reversible flag — deleting
a to-do means archiving it.

Schema v77 adds `todo_tasks.recurrence` (empty, `daily`, `weekly` or
`monthly`), `todo_tasks.remind_before` (minutes before the due time, 0 means no
reminder) and `todo_tasks.reminder_sent` (the one-shot nudge flag). Existing
tasks get no recurrence and no reminder.

Schema v80 adds `approval_receipts`, the append-only record of approval
decisions (see [approvals](approvals.md)). Triggers refuse any update or
delete of a receipt, so the record cannot be rewritten after the fact.

Schema v81 adds `backup_schedule`, the one row holding the backup schedule
(enabled, interval, retention, last run; see [backup](backup.md)). The
scheduled-backup passphrase is deliberately not stored here — it lives in an
owner-only file in the keys directory, because an archive contains this
database and could otherwise decrypt itself.
