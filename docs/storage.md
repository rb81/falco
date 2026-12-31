<!-- Describes shared SQLite storage and migrations. -->
# SQLite storage

The shared storage package opens the SQLite database and applies migrations.
Worker result metadata lives in the `results` table here; result text is
chunked into the content store (schema v32–v33 below). See
[results](results.md) and [content](content.md) for limits, chunking and
search. Conversation transcript search is described in the
[message inbox](inbox.md).

The shared storage package opens the database and applies migrations
atomically.

## Migrations

The current schema version is 98. This page describes selected migrations, not
all of them.

- **v2** — worker records.
- **v3** — moves worker guidance to the shared [message inbox](inbox.md).
- **v4** — ordered conversation turns and run state.
- **v5** — authentication and skills tables, and advances existing version 4
  databases on open. The migration runs once and adopts complete, recognized
  standalone auth and version-1 skills tables without replacing their records,
  including standalone skills databases with `user_version` 0 or 1. It rejects
  future versions, incomplete or changed auth/skills definitions and broken
  skill preference references. On later opens, version 5 and later validate
  these tables rather than recreating missing ones.
- **v6** — indexes existing conversation turns and keeps the index
  synchronized with inserts, updates and deletes.
- **v7** — bounded, user-editable agent
  [personality and general-instruction text](instructions.md); later opens
  validate its table rather than recreating it if missing.
- **v8** — worker origins and a durable handoff queue without changing
  existing workers or inbox history; earlier workers have no inferred origin.
  Later opens validate the handoff tables.
- **v9** — durable tool-call IDs on conversation turns so provider IDs are
  replayed unchanged on the paired call and tool result. Existing turns retain
  an empty ID and use the codec's turn-scoped local fallback. An existing column
  with an incompatible type, nullability or default is rejected rather than
  adopted by name.
- **v10** — application configuration and persistence tables (`plugins`,
  `plugin_instances`, `mcp_tools`, `model_roles`, `worker_models`,
  `model_catalog_cache`, `runtime_settings`, `worker_call_logs`), validated on
  subsequent opens.
- **v11** — a `title` column on `conversations` and the one-row `agent_profile`
  table (agent name and description).
- **v19** — the channel tables `contacts` and `channel_messages` and the
  `timers` table, and lets the `plugins.adapter` check accept `channel`.
  Contacts and messages keep the plugin id as plain text with no foreign key,
  so they stay when a plugin or instance is removed; timers are tied to their
  instance and are deleted with it.
- **v20** — lets `model_roles` hold a `guardian` role, adds the message states
  `quarantined` and `received` and a `verdict` column to `channel_messages`,
  and adds `channel_cursors` (one saved fetch position per instance, deleted
  with it).
- **v22** — replaces `contacts` with `people`, `contact_details` and
  `contact_changes` (see [contacts](contacts.md)), migrating existing rows.
- **v23** — `workspaces` (see [workspaces](workspaces.md)) and a nullable
  `conversations.workspace_id` that is set to NULL when its workspace is
  deleted.
- **v24** — `artifacts` (generated images and audio kept as blobs, deleted with
  their result; see [artifacts](artifacts.md)).
- **v25** — `voice_prefs` (one row of voice choices).
- **v28** — `inputs_json` (the input types a preset takes) on
  `worker_model_extras`.
- **v29** — `attachments` (uploaded files; see [attachments](attachments.md))
  and `worker_attachments` (the files handed to a worker).
- **v30** — `channel_messages.reply_to` (the received message a reply answers)
  and `inbox_messages.event` (1 for an event; see [inbox](inbox.md)).
- **v31** — `channel_messages.auth` (the sender checks a plugin reported; empty
  when unknown).
- **v32** — the content store tables (`content_items`, `content_chunks`,
  `content_chunks_fts`); see [content](content.md).
- **v33** — moves result chunks into the content store (copied one for one, so
  chunk numbers stay valid) and drops `result_chunks`.
- **v34** — `content_vectors` and `embed_settings` for the local
  [embedding layer](embeddings.md).
- **v39** — `agent_thoughts` and `thought_prefs` (see
  [orchestrator](orchestrator.md#agent-thoughts)).
- **v40** — `plugin_records` (see [plugin records](plugin-records.md#storage)).
- **v41** — optional remote provider columns on the embedding settings.
- **v44** — replaces the remote provider columns with `provider` (`local` or
  `inference`) and `provider_*` columns that name an inference plugin instance
  and model, drops the hardware setting, and rebuilds the index.
- **v45** — replaces retired local models with the current default.
- **v46** — a piece number on `content_vectors` so a chunk can hold one vector
  per piece.
- **v47** — durable chat-index progress and queue tables, source-change
  triggers and mail-index failure reporting.
- **v48** — per-workspace Library link modes, defaulting existing links to
  `reference`.
- **v49** — `attachment_originals`, separate from model images and PDF text.
  Historical files have no original row; deleting an attachment removes it.
- **v50** — immutable outgoing file bytes beside messages and timers. Snapshot
  writes share their owner's transaction and snapshots are deleted with that
  owner. A scheduled channel send also registers unknown recipients in the
  timer's creation transaction, so contact details and file snapshots cannot
  survive a failed timer insert.
- **v51** — worker-completion turns in the keyword and meaning chat indexes,
  including a backfill for existing conversations.
- **v52** — `cards` (one stored widget snapshot per card, deleted with its
  conversation) and `agent_card_templates` (templates the chat agent saved);
  see [cards](cards.md).
- **v54** — the memory bank (`memories`, `memory_versions`, `memory_settings`);
  see [memory](memory.md).
- **v55** — `inbox_messages.system` (1 for timer and autopilot notes).
- **v57** — `local_time` and `time_zone` on timers (empty-default columns;
  existing records keep empty values and their original UTC `run_at`).
- **v58** — nullable `timer_id` and `timer_run_at` on channel messages and a
  unique partial index for each linked occurrence. Historical messages have no
  association. Deleting a timer clears the reference rather than deleting the
  message or its attachment snapshots.
- **v59** — the durable timer-outcome handoff. Its occurrence key prevents
  duplicate notes; the timer transition and handoff, and later inbox insertion
  and delivery mark, each share a transaction. It does not change existing
  timer instants or message associations.
- **v60** — advances storage after enabling the files adapter.
- **v61** — the bounded, expiring opaque file-reference cache.
- **v62–v65** — once added managed-local file roots and cleanup jobs; v71 drops
  those tables.
- **v63** — also invalidates cached file references whenever instance settings,
  plugin identity/version, approved digest or network-approval flags change.
- **v64** — `file_target_approvals`, binding a remote files grant to its
  instance, backend, approved plugin digest, canonical target and explicit
  network and backend-specific confirmations. Account configuration changes
  invalidate those grants, and grant insertion, update or deletion invalidates
  cached file references. See [files](files.md).
- **v66** — a default-false acknowledgement for backends that declare
  non-atomic remote mutations; existing target grants do not inherit that
  consent.
- **v67** — separately, a default-false acknowledgement for create-only remote
  writes; earlier endpoint grants do not enable file creation.
- **v68** — invalidates file-account health when settings (including
  secret-only updates through the plugin store), enabled state, access, plugin
  identity/version, approved digest, network choices or endpoint grants change.
  It clears old file checks whose configuration was not bound, preserves other
  adapters' health, and validates the new invalidation triggers on later opens.
  File checks record their generic result before releasing the account's
  authorization lease, so a later configuration change cannot resurrect it.
- **v69** — one short-lived `instance_health_checks` token per account. Only
  the latest started check can record health, and tokens are retired on
  completion or abandonment and cascade on account deletion. File configuration
  changes invalidate pending tokens. Effective tool approval, version or
  definition changes invalidate both file health and tokens; unchanged syncs
  and routine reloads do not. Existing file checks without these generation and
  policy bindings are cleared during migration.
- **v70** — `plugin_state` (`plugin_id`, `enabled`): a row exists only for a
  plugin the user switched off, so no row means on. The plugin store folds it
  into each instance's `Enabled`; the instance's own switch is never changed.
- **v71** — drops the managed-local file tables added by v62–v65.
- **v72** — `library_files.author` (`user` or `agent`, existing files are the
  user's) and `library_delete_requests`, the queue of file deletions the agent
  asked for.
- **v73** — `kind`, `new_name` and `content` on `library_delete_requests` so a
  request can also be an edit of the user's file.
- **v74** — the calendar invitation tables, all removed with their calendar:
  `calendar_settings` (invite switch, mail account, refresh interval, probe and
  refresh results), `calendar_actions` (held and finished actions),
  `calendar_event_cache` and `calendar_changes`.
- **v75** — `calendar_settings.server_sends_mode`.
- **v76** — the To-do tables `todo_groups`, `todo_tasks` and `todo_task_deps`
  (see [To-dos](todos.md)): tasks belong to their group and are removed with
  it, statuses and priorities are schema-checked, overdue is derived at read
  time and never stored, and `archived` is a reversible flag — the delete tools
  archive a to-do rather than hard-deleting it.
- **v77** — `todo_tasks.recurrence` (empty, `daily`, `weekly` or `monthly`),
  `todo_tasks.remind_before` (minutes before the due time, 0 means no
  reminder) and `todo_tasks.reminder_sent` (the one-shot nudge flag). Existing
  tasks get no recurrence and no reminder.
- **v78** — `calendar_created_events`, the event ids the calendar adapter
  created, which its ownership check consults when a server reply names no
  organizer. See [calendar](calendar.md).
- **v80** — `approval_receipts`, the append-only record of approval decisions
  (see [approvals](approvals.md)). Triggers refuse any update or delete of a
  receipt, so the record cannot be rewritten after the fact.
- **v81** — `backup_schedule`, the one row holding the backup schedule
  (enabled, interval, retention, last run; see [backup](backup.md)). The
  scheduled-backup passphrase is deliberately not stored here — it lives in an
  owner-only file in the keys directory, because an archive contains this
  database and could otherwise decrypt itself.
- **v82** — `reading_grants` and `reading_requests` (per-instance web-reading
  grants and pending requests; see [reading](reading.md)) and widens
  `plugins.adapter` to accept `reading`.
- **v83** — widens `timers.status` to accept `review`, the state of a timer
  that came due while Falco could not run it and waits for the agent's decision
  (see [timers](timers.md)). The table is dropped and recreated, so the rows of
  the tables that reference it (`channel_timer_files`, `channel_messages`) are
  snapshotted first and restored after, because the drop fires their
  `ON DELETE` actions. Later opens accept any timers definition whose status
  list already includes `review`, including ones with columns added by later
  migrations, and the rebuild copies back only the columns the new table
  defines. The rebuild preserves the timer ID allocation high-water mark
  even when the most recently allocated timers were deleted.
- **v84** — added `timers.review_decision` and `channel_messages.notice_decision`,
  the columns that record what the agent decided on the owner objects, plus a
  `notices` table. The columns are added only when missing, so re-running the
  migration on a rewound database is safe. Version 85 removed the table and the
  message column again; `timers.review_decision` stays.
- **v85** — drops the `notices` table and `channel_messages.notice_decision`
  added in v84; `timers.review_decision` is kept for the timer review flow (see
  [timers](timers.md)). Each is dropped only when present, so re-running the
  migration on a rewound database is safe.
- **v86** — adds `workspaces.system` (a workspace Falco itself owns) and
  `workspaces.hidden` (the user's choice to keep it out of the chat list), and
  seeds the system-owned **Back Office** workspace with its notice text when no
  system workspace exists. Each column is added only when missing and the seed
  runs only when absent, so re-running the migration on a rewound database is
  safe and never duplicates the workspace; a name the user already used gets a
  numbered suffix rather than failing the upgrade. See
  [workspaces](workspaces.md).
- **v87** — adds `conversations.origin_chat_id`, the working chat a user chat
  was opened from when the agent sent its one message to the user with
  `message_user` (see [workspaces](workspaces.md) and
  [orchestrator](orchestrator.md)). The column references `conversations` itself
  with `ON DELETE SET NULL`, so deleting the origin chat clears the reference
  instead of leaving it dangling; it is added only when missing, so re-running
  the migration on a rewound database is safe.
- **v88** — replaces the Back Office workspace's stored notice text (the
  `instructions` of the system-owned workspace) with the current notice, which
  tells the agent about its one `message_user` message per run; the text
  version 86 seeded predates that tool. Only the system workspace row is
  updated — its instructions are Falco's own text and refuse user edits — so
  fresh databases (version 86's seed, then this update) and upgraded ones end
  up with the same text, user workspaces keep their own instructions, and
  re-running the migration on a rewound database writes the same text again.
  See [workspaces](workspaces.md).
- **v89** — replaces the notification bell's reply trigger
  (`notify_agent_replied`) with a corrected definition on every database that
  carries it. The old trigger fired on every run that left the running state,
  so a quiet run — one that answered with the NO_REPLY sentinel and said
  nothing visible — rang the bell pointing at a chat where nothing was said.
  The corrected trigger fires only when the run needs attention (it did not
  end idle with outcome completed) or when its newest assistant turn is a real
  reply. The bell's tables and triggers are created by the web server at
  start-up, not by migrations, so the migration drops the old trigger and
  recreates it only where the `notifications` table exists; a database without
  it gets the trigger from the web server's start-up schema, which carries the
  same definition (kept in `internal/storage` and shared with
  `internal/web`), so old and new installations behave identically and
  re-running the migration on a rewound database writes the same trigger
  again. See [web](web.md).
- **v90** — adds `channel_messages.archived_at` and
  `channel_messages.deleted_at`, the Mailbox's filing columns (see
  [channels](channels.md)): `archived_at` marks a message the user filed into
  the Archive (organizational only — the message stays visible to the agent
  and searchable), `deleted_at` marks a message in the Trash (it leaves the
  agent's sight, the listings and the search index until restored). Both are
  plain nullable timestamps with a partial index each
  (`channel_messages_archived`, `channel_messages_trashed`) for the Archive
  and Trash box listings. Each column is added only when missing and the
  indexes use IF NOT EXISTS, so re-running the migration on a rewound
  database is safe; no status CHECK changes and no table rebuild.
- **v91** — refreshes the bell trigger on existing databases. Blank assistant
  turns and `NO_REPLY` after trimming the same Unicode whitespace as Go's
  `strings.TrimSpace` do not notify on a completed run. Runs that need
  attention still notify.
- **v92** — removes the source-chat reference from `timer_outcomes`, retaining
  queued and delivered outcomes without tying them to chat deletion. An index
  keeps the delivery sweep from scanning completed handoffs. The migration also
  raises the timer ID allocation floor from surviving timers, outcome rows,
  and the canonical scheduled-send keys of outgoing messages. It cannot
  reconstruct IDs left in none of those records by the earlier v83 rebuild.
- **v93** — records Back Office provenance in `conversations.automated_source`
  independently of the origin chat. Existing conversations with a non-null
  `origin_chat_id` get `back_office`; other rows keep the empty default.
- **v94** — replaces the bell's reply and worker triggers so activity in Back
  Office stays quiet. Removes old bell entries for chats still in that
  workspace. Explicit messages delivered to the global list are unchanged.
- **v95** — adds the plugin store's local state and download cache tables
  (`plugin_store_state`, `plugin_store_cache`; see [plugin store](plugin-store.md)).
- **v96** — adds `plugin_store_packages`, the cached registry packages kept
  after uninstall so a later delete can purge them.
- **v97** — adds `plugin_origins`, recording where each installed plugin version
  came from (bundled, registry or user).
- **v98** — makes Back Office delivery explicit (see
  [workspaces](workspaces.md#the-back-office-workspace)): adds
  `conversations.user_delivered`, set on a system-workspace working chat when a
  run produced an owner-visible outcome (a `message_user` chat or a channel
  message that was sent or may have been sent), refreshes the stored Back
  Office notice to state plainly that the user never sees the workspace, and
  refreshes the reply bell trigger so a visible reply in a mail-linked Back
  Office chat rings the bell once when nothing was ever delivered to the user.

Schema matching is deliberately conservative: equivalent but differently
written definitions may also be rejected. Migrations run in one transaction;
failure leaves the previous schema, version and records intact. This is not a
general validation of all existing shared tables or their data. See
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

`storage.Open` starts every transaction by taking the write lock
(`_txlock=immediate`), so concurrent writers wait (up to the busy timeout)
instead of failing with "database is locked" after reading first.
