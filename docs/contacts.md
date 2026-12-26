# Contacts

The contact book is shared by every plugin that has been given access. It
lives in `internal/contacts` and knows nothing about any provider.

## Model

- **Person**: a name, a group (free text, for example "Family"), optional notes
  and a "This is me" mark. Only one person can be me.
- **Detail**: one address of a person (`identifier`, `identifier_type`, a
  `label` such as "work"). An address belongs to exactly one person.
  - `status`: `pending`, `approved` or `blocked`. Approval is per address.
  - `is_approver`: may approve things for the user.
  - `source`: `user`, `outbound`, `inbound` or `agent`.
  - `plugin_ids`: the plugins that sourced or used the address.

Sending to, or receiving from, an unknown address creates a pending detail
(see [channels](channels.md)). Old flat contacts were migrated (schema 22), one
person per distinct address.

## Agent tools

Offered by channel instances (see [channels](channels.md)); an agent sees only
approved details of the identifier types its plugin declares.

- `list_contacts` (`query`, `group`, `limit` — default 50, at most 200): people
  and details, with `is_me`.
- `add_contact`: a new person or detail. It stays `pending`. Every address is
  checked against the book and against the rest of the call before anything is
  written, and the call undoes what it already wrote if a later write fails;
  only a process crash mid-call can leave part stored.
- `edit_contact`, `delete_contact`: never applied directly. They are queued
  as a change for the user to approve or reject.

Agents can never change an address, status, approver flag or the "me" mark,
and cannot delete the person marked me. Limits cap pending agent additions,
pending changes, details per person and total people.

## Scheduled sends

Creating a scheduled channel send registers its unknown recipients as
pending details in the same transaction as the timer and the attachment
snapshots. Preparation itself is read-only and preserves any existing
status; a recipient that is blocked is rejected when the timer is
persisted. Approving a contact before the due time only changes the
contact; it does not send the message early. If a pending address is
removed, the send is held when it runs; if it is blocked, delivery is
prevented. The Timers page shows each recipient's current contact state
and links to the Contacts page. When a scheduled message is held, its
originating chat receives a note linking to Review; the note does not
approve or release the message.

## Approval

Pending changes appear in the shared approval dialog (any page) and on the
Contacts page; the count shows in the sidebar. Approve applies the change;
reject discards it. If the target is gone, approving fails and the change is
marked rejected.

## Approval hooks

`Store.OnApproved(fn)` registers a listener called after an address becomes
approved by the user. It runs on its own goroutine. The calendar uses it to
release actions held for that address.

## User control

The Contacts page lets the user add, edit, group, delete, mark "This is me",
and approve, block or set approver per address. Adding and editing a person
happen on their own pages (`#/contacts/new`, `#/contacts/<id>/edit`, served by
`GET /api/people/{id}`); a single address or label stays a small dialog.
Settings → Channels shows a
notice with a link until someone is marked me. The marked person's name (only
the name) is added to the model context.

Blocking an address hides its received mail from agent search, direct message
tools and message reference cards, and removes its search chunks and vectors.
Unblocking restores previously accepted mail to the index in the same transaction.
It does not release quarantined mail.

API: see [web](web.md).
