# Approval receipts

Every approval decision made at a decision chokepoint leaves an immutable
receipt, so past decisions can be audited later — including the automatic
outcomes listed below (a target that is already gone, a superseded hold),
which carry a note saying why. Package: `internal/approvals`. Table
`approval_receipts`, added in schema v80 (see [storage](storage.md)). Endpoint: `GET /api/approval-receipts` (paged,
optional `kind` filter). Receipt `summary` and `note` text can quote plugin or
provider words, so both are redacted with the known-secret redactor before the
listing serves them. Page: the **Decided** section of the Review page.

## What a receipt holds

One row per decision: the kind (message, quarantine, contact, library,
calendar, memory, reading), the source row (for example `contact_changes:12`), a
human-words summary of what was asked, who asked (the agent, or the guardian
for flagged incoming mail), the decision, when, and a note for automatic
outcomes.

Decisions: `approved`, `rejected`, `discarded`, `deleted`, `superseded`.

## Immutability

The table is append-only: database triggers refuse any `UPDATE` or `DELETE`,
so a receipt cannot be rewritten or removed after the fact. Most receipts are
written in the same transaction as the decision they record, so the two
commit or fail together. Calendar approvals are the exception: `ApproveHeld`
approves the attendees first, then writes the receipt in its own transaction
(`approvals.RecordDB`).

## Where receipts are written

Each approval kind records at its decision chokepoint:

- **Contact changes** — `contacts.Store.decide`: approve, reject, and the
  automatic rejection when the target contact is already gone.
- **Library requests** — `library.Store.decideRequest`: approve, reject, and
  the automatic rejection when the file is already gone.
- **Memories** — `memory.Service.setStatus` (a waiting memory approved, or
  archived without approving) and `Forget` (a waiting memory deleted).
- **Messages** — `channel.Client.Release` (a held send approved; a
  quarantined message admitted) and `Discard` (either kind discarded).
  Releasing held mail when a sender is approved records each message with a
  note.
- **Calendar invitations** — `calendar.Client.ApproveHeld` and `Discard`,
  plus the automatic supersede when a newer action on the same event replaces
  a held one.
- **Web addresses** — `reading.Client.DecideRequest`: approving (this page or
  the whole site) or rejecting a pending address request.

Approving a pending contact address directly (`contacts.Store.SetDetail`, for
example when a calendar invitation is approved) leaves no receipt; decisions on
the contact change queue (`contacts.Store.decide`) do.
