# Timers

`internal/timers` stores things to do later and runs them. It is a core service
with no knowledge of any provider.

- **Reminder:** text that comes back to the conversation at the due time.
- **Plugin action:** an instance, an operation and arguments. Only operations the
  plugin marks `schedulable` are accepted. When the timer fires the adapter checks
  the instance, access level and contact approvals again, so a timer can never do
  more than the agent could do at that moment.

The agent uses `timer_create`, `timer_list` and `timer_cancel`. The legacy
`timer_create` operation keeps its RFC3339 `run_at` field and can still create
reminders, schedulable plugin actions and repeating timers. The separate
`schedule_send` operation creates only one-shot channel sends from a local
date and time; an omitted zone uses the owner's saved IANA zone, or UTC when
that setting is empty. An explicit zone overrides the saved zone. IANA zones are checked,
clock-change gaps are rejected, and a repeated clock time requires an explicit
`first` or `second` choice. If it is ambiguous, both offset-qualified
candidates are returned so the caller can choose. The selected instant must
be strictly in the future and no more than 366 days away. The user lists and
cancels timers on the Timers page; a reminder row shows a bounded preview of
its text there (redacted, cut at 120 characters with a marked ellipsis).
The timer stores the UTC instant and the original local date/time and resolved
zone. Creation checks again that this instant is still in the future. Legacy
timers retain empty local-time metadata and their existing time tolerance.

## Rules

- At most 100 pending timers; at most 366 days ahead; arguments up to 64 KiB;
  repeats at least every 5 minutes.
- A timer runs only after an atomic claim, so it never runs twice at once.
- A one-shot timer more than 10 minutes late is `missed`, not run. A repeating
  timer skips missed occurrences and waits for the next.
- The idempotency key is `timer-<id>-<run time>`, so a retry cannot send twice.
- A timer left `running` by a stopped process becomes `uncertain` and is not
  retried.
- Timer diagnostics expose only bounded reason codes. Historical free-text
  details are treated as unknown, not shown to the user or agent.
- Timers belong to their instance: uninstalling the plugin deletes them.
- Deleting a conversation removes its reminders in the same transaction. A
  plugin timer whose conversation was deleted keeps its schedule but notifies
  no one: its conversation link is cleared, and both the outcome queue and the
  inbox accept a system note only for an existing conversation.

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

Scheduled sends on the Timers page show their saved payload, current contact
states and the linked message's outcome. A repeat shows its next occurrence
separately from its latest recorded outcome. A pending repeat can be cancelled
even after earlier occurrences were recorded; running timers and pending
occurrences already linked to a message cannot be cancelled. Only one-shot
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
## Failure guidance and outcome notes

For failed scheduled sends, the channel adapter maps known account, approval,
recipient, attachment and rejection errors to safe guidance without displaying
provider or plugin error text. Disabled accounts are distinct from revoked
access or plugin approval, including changes rechecked at runtime handoff and
during attachment transport. Unknown failures use a generic explanation.
Each sent, held, failed, uncertain or missed scheduled-send occurrence queues
one bounded system note for its originating chat. The timer state and the
handoff are saved together, and the handoff enters the inbox atomically. If the
inbox is full it waits for space; a restart retries the handoff, not the send.
The notes link to Timers, and held notes also link to Review. An occurrence
recovered while running is reported as uncertain.
