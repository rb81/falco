<!-- Describes the To-do store (internal/todos). -->
# To-dos

`internal/todos` is Falco's personal to-do store: named **groups** of **tasks**.
The owner and the chat agent plan work in the browser and in chat. To-dos are
core data: no adapter, plugin or vendor is involved, and they are separate
from workers, timers and contacts. Archiving is the reversible way to hide a
group or task; permanent deletion exists too, but only for the owner through
the web API — the chat agent's tools can archive, never delete.

## Data model

- A **group** has a name (1–120 code points), an optional description (up to
  2,000 bytes), an explicit order and an archived flag.
- A **task** belongs to one group and has a title (1–200 code points), an
  optional description (up to 8,000 bytes), a free-text owner label (up to
  100 code points, blank means unassigned; a label confers no rights), a status
  (`open`, `in_progress`, `completed`, `cancelled`), a priority (`low`,
  `normal`, `high`, default `normal`), an optional due time (an explicit
  instant plus an optional IANA display zone), a recurrence rule (empty,
  `daily`, `weekly` or `monthly`), a reminder offset (`remind_before`, minutes
  before the due time, 0 means none), up to 20 same-group prerequisites, an
  explicit order and an archived flag.
- IDs are 32-character lowercase hex from `crypto/rand` and are never reused.
  Timestamps are UTC RFC3339Nano. Lists sort by `sort_order`, then
  `created_at`, then ID. Reordering swaps `sort_order` with the neighbour in the
  same list.
- Reads also derive two readouts, never stored: `overdue` (below) and
  `prereqs_done`, the count of a task's prerequisites whose status is
  `completed`, so "1 of 2 done" is visible instead of a silent count.

## Rules

- Caps: 100 active groups, 10,000 groups in total, 10,000 tasks in total. A
  write that hits a cap fails cleanly with no partial change. Restoring a
  group over the active-group cap fails with a conflict.
- **Overdue is derived, never stored**: a task is overdue only when it is
  `open` or `in_progress`, not archived, and its due instant is before now.
  Completed and cancelled take precedence.
- Completing sets `completed_at` and clears `cancelled_at`; cancelling does
  the reverse; reopening clears both. Every accepted write updates
  `updated_at` — except reorder swaps (`move_group`/`move_task`), which only
  exchange `sort_order`. A caller may pass the expected `updated_at`; a stale version
  fails with a conflict and changes nothing.
- Prerequisites are informational, never block completion. Self-links,
  duplicates, unknown IDs, cross-group links, more than 20 and any cycle are
  rejected; the whole affected graph is checked in the same transaction as
  the write, so a rejected write leaves no partial change.
- Archive hides: archiving a group hides its tasks. Restore is always
  available, including through an edit — a patch with `archived: false`
  un-archives, so editing closes the loop without a separate restore call.
- **Permanent deletion** (`DeleteGroup`, `DeleteTask`) removes the rows, their
  prerequisite links and their search index entries in one transaction, and
  cannot be undone. Deleting a group cascades to its tasks through the schema;
  deleting a task drops prerequisite links in both directions. Deleting an
  active group frees its slot under the active-group cap. The chat agent's
  tools never call these — its `delete_*` tools archive instead.
- **Moving a task to another group** sets `group_id` on an edit: the task
  keeps its own archived flag, is appended at the end of the target group's
  order, and its prerequisites are cleared unless the same edit supplies new
  ones valid in the target group (reverse links from tasks of the old group are
  dropped, because prerequisites are always same-group). The target group must
  exist and be active; an unknown target is not-found, an archived one is
  refused with a corrective message.
- **Recurring tasks**: completing a task whose `recurrence` is set spawns the
  next occurrence in the same group, in the same transaction — same fields and
  prerequisites, due time advanced by the rule in the task's zone (monthly
  clamps to the target month's last day), past occurrences skipped, open
  status, fresh reminder, appended at the end of the order. At the total-task
  cap the completion still stands and nothing is spawned.
- **Task-native reminders**: `remind_before` arms a one-shot nudge at due time
  minus the offset. A reminder needs a due time: setting an offset without one
  (or clearing the due time while an offset is set) is refused with a
  corrective message, because there would be nothing to be reminded about. A
  background sweep (every 30 s) delivers the nudge through the configured
  `Remind` hook — conversation-independent, so the nudge follows the owner
  instead of one chat. The sweep claims each task with a conditional update
  before calling the hook, so a task edited or re-armed in between is skipped
  rather than overwritten by a stale mark, and the sent-mark leaves
  `updated_at` alone: a delivered reminder is not an edit and causes no
  version conflict. Delivery is at-most-once across a crash and at-least-once
  across a hook error: a crash after the claim but before the hook runs loses
  that one nudge, while a hook that delivered but returned an error has its
  claim reset and the nudge delivered again on a later sweep. Changing the due
  time or the offset re-arms it. Completed, cancelled and archived tasks never
  fire.
- Lists are paged (`limit` 1–50, `offset` 0–10,000, returning `total`, `more`
  and `next_offset`; the web UI pages by 20) and text-searched with a literal
  substring, case-insensitive for ASCII (SQLite LIKE folds ASCII case only),
  wildcards escaped, applied before paging. Task lists also filter by status,
  by exact owner label (ASCII case-insensitive) and by priority. Invalid
  filters are errors, not ignored. The due zone is validated as an IANA name
  ("Local" refused); wall-clock resolution and gap/ambiguity handling are done
  by `ResolveLocal` in this package (`duetime.go`), which the web API calls. A due time without its own zone is
  displayed in the owner's saved zone (UTC when none is saved); a saved task
  keeps its captured zone.

## Search index

When a content store is configured, group names/descriptions are indexed under
kind `todo` with ref `group/<id>`, and task titles/descriptions with ref
`task/<id>`, in the **same transaction** as the data change (the content store
provides `SaveTx`/`DeleteTx` for this). Only active groups and their
non-archived tasks are indexed; owner labels and due details are not indexed.
Group archive removes the group and all its task entries; group restore
re-indexes only tasks that are not individually archived; a task restored
under an archived group stays out of the index until its group is restored.
Permanent deletion removes the same entries for good. A failed index write
rolls back the whole change. Stored text is data, never an instruction.

## Chat tools and search

Only the chat orchestrator has the ten To-dos tools; workers never see them.
Each has a strict schema (no extra properties, bounded lengths, enums); unknown
fields, `null` and trailing JSON are rejected. `list_groups` and `list_tasks`
are paged (`limit` 1–50, `offset` 0–10,000, returning `total`, `more`,
`next_offset`) and return stable IDs; `list_tasks` with a `task_id` returns the
single-task card instead of a list, and its list form filters by query,
status, owner and priority. `add_task` and `edit_task` return the task card;
`add_group` returns the group card. `edit_task` also moves a task to another
group (`group_id`), sets its recurrence and reminder, and un-archives it
(`archived: false`); `edit_group` likewise un-archives. `move_task` and
`move_group` swap a row with its neighbour (up/down). The `delete_*` tools
archive (never permanently delete) and only when the user asked for removal;
permanent deletion is the owner's web API only.
Writes are marked mutating, so a storage failure is never reported as success.
Tool descriptions say these are personal plans, not workers or timers, and that
a status is not proof that external work happened. See
[orchestrator](orchestrator.md).

The unified `search` tool has a `todos` area over the indexed names and
descriptions: keyword, and meaning when the embedding layer is on. Task hits
carry `id` and `group_id`, so the agent can call `list_tasks`. See
[search](search.md).

## Chat cards

When a cards service is configured, the service builds two fixed-template cards
through the generic `cards.Service.Create` path (lint, redaction, render check,
snapshot); `internal/cards` itself stays meaning-agnostic:

- **Group task list** (`todo-group`): name, description, the first 8 active
  tasks with status label, due text and a prerequisite count, and a truthful
  "N more" note.
- **Single task** (`todo-task`): title, group, owner, priority, status label,
  repeat rule and reminder, due text with zone, and up to 3 prerequisite names
  with their states plus an "x of y done" count and an "and N more" note.

Every status is shown as a word with a tone class, never colour alone. Text is
truncated at a UTF-8 boundary and marked "(truncated)". Cards hold no controls
or scripts and are snapshots, not live views. A card failure is reported as an
error and never claimed as a marker; list and edit work without it. The tool
result carries a fixed generic `card_note` (for example "the task card could
not be made"); the detailed error is written to the server log only, so
backend detail never reaches the model.

## Web UI

An accessible To-dos page at `#/todos` (own sidebar item; the Tasks page and
`/api/workers` keep their worker meaning) lists groups with search, an
active/archived/all filter, server paging by 20, up/down icon buttons (never
drag-only), archive with a confirmation that says what gets hidden, restore,
permanent delete with a confirmation that says it cannot be undone, and a
create/edit form page (`#/todos/new` creates, `#/todos/<group id>/edit`
edits). `#/todos/<group id>` shows the group's tasks with
query, status, owner, priority and archived filters, paging, a selection
checkbox per row with a bulk bar (archive, restore, move to group…, mark
completed), the same reorder and archive actions, a task form page
(`#/todos/<group id>/new` creates, `#/todos/<group id>/<task id>` edits)
with title,
description, owner, priority, status, group — changing it moves the task —,
due as a local wall time plus an IANA zone prefilled with the owner's saved
zone and a live preview of the resolved instant, repeat rule, reminder,
an archived switch that un-archives on save, and a same-group prerequisite
picker capped at 20, and, on the task list rows, the "x of y done"
prerequisite readout (with an "Unmet" pill when a completed task has unmet
ones), and a 60-second
overdue-label refresh that stops on route cleanup. Empty states distinguish no
groups, an empty group, no matches and no archived items; errors stay inline
with Retry. Follows `docs/design-language.md` and WCAG 2.2 AA.

## HTTP API

The API is under `/api/todos` behind the session, CSRF and origin checks with
strict JSON and bounded query parameters: `GET|POST /api/todos/groups`,
`GET|PUT|DELETE /api/todos/groups/{id}`, `POST …/{id}/archive|restore|move`,
`GET|POST /api/todos/groups/{id}/tasks`, `GET|PUT|DELETE /api/todos/tasks/{id}`,
`POST /api/todos/tasks/{id}/archive|restore|move`, `POST /api/todos/tasks/bulk`.
The DELETE routes answer 204 and remove the row for good (a group takes its
tasks with it); archiving stays the reversible option.
Status codes: 400 invalid input, 404 unknown ID, 409 stale `updated_at`,
restore over the active-group cap or any cap reached, 413 body too large, 415
non-JSON body, 500 otherwise. Due times
accept `due_at` (RFC3339 with offset) or `due_local` + `due_zone` + optional
`fold`, resolved server-side: gaps are rejected, ambiguous times need
`first`/`second`. Web edits carry `updated_at`; a stale version returns 409 and
the form keeps the entered values. Task bodies also accept `recurrence`,
`remind_before`, `group_id` (move) and `archived` (restore on edit); group
bodies accept `archived`. Task list queries accept `status`, `owner`,
`priority`, `q`, `archived`, `limit`, `offset` (the task-only filters are
rejected on group lists). The bulk endpoint takes `{action, ids (1–50),
group_id?, status?}` with action `archive`, `restore`, `move_group` or
`status`, applies each id on its own, and answers `{done, failed:[{id,
error}]}`. A failed id carries the corrective message for known problems
(invalid input, conflict, limit reached) or a fixed generic text otherwise;
raw internal error text is never returned.

## Boundary

To-dos do not reuse the worker, timer, contact or workspace stores, badges or
approval flows, and the existing Tasks page and `/api/workers` keep their
behaviour and names. A task-native reminder is not a timer row: it is stored
on the task and delivered once through the notification bell, so it is not
bound to a conversation. See [storage](storage.md) for the schema (To-do tables
added in version 76, recurrence and reminders in version 77)
and [content](content.md) for the index.
