# Timers

`internal/timers` stores things to do later and runs them. It is a core service
with no knowledge of any provider.

- **Reminder:** text that comes back at the due time in a fresh Back Office
  chat that carries it.
- **Plugin action:** an instance, an operation and arguments. Only operations the
  plugin marks `schedulable` are accepted. When the timer fires the adapter checks
  the instance, access level and contact approvals again, so a timer can never do
  more than the agent could do at that moment.

The agent uses `timer_create`, `timer_list`, `timer_cancel`, `timer_run` and
`timer_discard`. The legacy
`timer_create` operation keeps its RFC3339 `run_at` field and can still create
reminders, schedulable plugin actions and repeating timers. The separate
`schedule_send` operation creates only one-shot channel sends from a local
date and time; an omitted zone uses the owner's saved IANA zone, or UTC when
that setting is empty. An explicit zone overrides the saved zone. IANA zones are checked,
clock-change gaps are rejected, and a repeated clock time requires an explicit
`first` or `second` choice. If it is ambiguous, both offset-qualified
candidates are returned so the caller can choose. The selected instant must
be strictly in the future and no more than 366 days away. The user lists, cancels and deletes timers on the Timers page; a reminder row
shows a bounded preview of
its text there (redacted, cut at 120 characters with a marked ellipsis).
The timer stores the UTC instant and the original local date/time and resolved
zone. Creation checks again that this instant is still in the future. Legacy
timers retain empty local-time metadata and their existing time tolerance.

## Rules

- At most 100 pending timers; at most 366 days ahead; arguments up to 64 KiB;
  repeats at least every 5 minutes.
- A timer runs only after an atomic claim, so it never runs twice at once.
- A timer late by more than the grace period is never run late at a surprising
  time: within 30 days it waits in `review` for the agent's decision, offered
  in a fresh Back Office chat whether or not its originating chat still exists
  (see below); beyond that window it is discarded as before — a one-shot is
  `missed`, a repeat skips to its next occurrence.
- The idempotency key is `timer-<id>-<run time>`, so a retry cannot send twice.
- A timer left `running` by a stopped process becomes `uncertain` and is not
  retried.
- Timer diagnostics expose only bounded reason codes. Historical free-text
  details are treated as unknown, not shown to the user or agent.
- Timers belong to their instance: uninstalling the plugin deletes them.
- Deleting a conversation unlinks its timers in the same transaction: they keep
  their schedule and their text, and a fire after the deletion still opens a
  fresh Back Office chat. Scheduled-send outcomes do not depend on the
  originating chat and survive its deletion.

## What a fire opens

The trigger pathway (see [workspaces](workspaces.md)) opens a fresh Back Office
chat and wakes the agent for an on-time reminder, a late review offer, a
scheduled action outcome or a timer problem. Reviewing a reminder does not
open another chat. Scheduled actions are a standing order — they still execute directly
at fire time with all the adapter's checks; only the record of what happened
moves into the chat, so the agent can react, for example to report a failure.

## Late timers and review

When the machine was asleep or Falco was stopped, timers come due unrun. The
sweep never runs them late: within 30 days it moves each to `review` and offers
it in a fresh Back Office chat — the status change and the chat commit in one
transaction, so a restart never leaves one without the other. The chat's event
names the timer and its due time and tells the agent to use `timer_run` or
`timer_discard`, and the waker runs the agent there. The offer no longer depends
on the originating chat: the timer is linked to the offer chat instead, which
keeps that chat connected to a surviving object while the timer lives. Beyond
the 30-day window the timer is discarded as before — a one-shot is `missed`, a
repeat skips to its next occurrence.

- `timer_run` returns a reminder's text in the reviewing chat, without starting
  a second working chat. For scheduled actions it executes the timer now, with
  the normal claim, idempotency key and outcome recording. A repeating timer
  handles its most recent elapsed
  occurrence as of the decision — so occurrences that elapsed while the timer
  waited are covered by that one decision — and then continues with its next
  future occurrence.
- `timer_discard` drops it: a one-shot becomes `missed`, a repeat returns to
  `pending` at its next future occurrence. A tracked occurrence records its
  `missed` outcome like any other.

Only the most recent elapsed occurrence of a repeat is ever offered; earlier
ones are discarded when the timer is offered, and the 30-day window is
measured against the offered occurrence. An occurrence more than 30 days late
is discarded as before with no offer chat. If the offer chat cannot be created
the offer waits for the next sweep. A timer in `review` survives restarts. If
its offer chat is deleted, a later sweep opens a replacement without running
the timer or changing its offered occurrence. The timer is listed by
`timer_list` and shows on the Timers page as Waiting for review. The agent
resolves it with `timer_run` or `timer_discard`; the owner can also cancel it
there. The owner can hard-delete any timer that is not running from the Timers
page; the agent and workers only ever cancel (archive) them.

## Scheduled channel sends

An adapter may implement `Preparer` to validate arguments and return a `Prepared`
snapshot writer. The service persists arguments and snapshots in the same
transaction as the timer; a failure rolls everything back. For scheduled
channel sends, the adapter's writer also registers unknown recipients as
pending contacts in that transaction. Preparation itself is read-only, and a
blocked recipient found again during persistence rejects the whole timer.
`TimerID(ctx)` returns the claimed timer's id from a context value the service
sets at claim time, never from agent-supplied ids. Channel file sends use this to retain the selected original
bytes and metadata, then repeat source, digest, contact, access and plugin/tool
approval checks before delivery. Changed or missing files fail rather than
sending a replacement.

## The Timers page

The page splits the list into two tabs — **Reminders** (text reminders) and
**Scheduled actions** (instance-backed timers, including scheduled sends) —
each with its own search box and status filter above one table. Scheduled sends
on the Timers page show their saved payload, current contact
states and the linked message's outcome. A repeat shows its next occurrence
separately from its latest recorded outcome. A pending repeat can be cancelled
even after earlier occurrences were recorded; running timers and pending
occurrences already linked to a message cannot be cancelled. A timer waiting
for review can be cancelled too. Any timer that is not running can be
hard-deleted with its history — the page asks first; the agent and
workers only ever cancel, never hard-delete. Only one-shot
pending sends can be edited. A one-shot pending send can be replaced only
after review: the edit form is its own page (`#/timers/<id>/edit`, opened from
the timer's details page) and a transaction cancels the old version and
creates a new timer
with a new id and freshly prepared snapshots. A competing claim, cancellation
or replacement wins instead; a failed replacement leaves the old timer intact.
The review preview accepts a request body up to 30 KiB; the confirmed
replacement accepts up to the 64 KiB argument limit plus 4 KiB for prepared
file metadata and the review token. The session gate and the handler enforce
the same limits, and the prepared arguments themselves must still fit the
argument limit. Failed and uncertain sends are not retried.
## Failure guidance and outcome chats

For failed scheduled sends, the channel adapter maps known account, approval,
recipient, attachment and rejection errors to safe guidance without displaying
provider or plugin error text. Disabled accounts are distinct from revoked
access or plugin approval, including changes rechecked at runtime handoff and
during attachment transport. Unknown failures use a generic explanation.
Each sent, held, failed, uncertain or missed scheduled-send occurrence queues
one bounded outcome, delivered as a fresh Back Office chat that records it and
wakes the agent there, even if the schedule had no originating chat or that
chat was deleted. The timer state and the handoff are saved together, and
the outcome chat and its delivered mark commit atomically. If the chat cannot be
opened the handoff waits for the next sweep; a restart retries the handoff, not
the send, and never leaves a duplicate chat behind. The outcome text links to
Timers, and held outcomes also link to Review. An occurrence recovered while
running is reported as uncertain.
