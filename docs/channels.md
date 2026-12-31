# Channel adapter

`internal/channel` lets the agent send messages (email first) through any plugin
that declares `adapter: channel`. Like the calendar adapter it never names a
plugin. The adapter owns the rules; the plugin only talks to one provider.

## Who owns what

| Layer | Owns |
| --- | --- |
| Plugin (such as `smtp`) | One provider's protocol, run in the [plugin runtime](plugin-runtime.md). Its own extra actions. |
| Adapter | The fixed tools, input checks, contact rules, access levels, error mapping, message log, result framing. |
| Instance | One account: settings, secrets, access level, on/off. |

## Tools

- `send` (class send): `recipients` (each `identifier`, optional `identifier_type`
  and `name`, `role` of `to`, `cc` or `bcc`), `subject`, `body`.
  Plugins declaring `attachments: true` also accept the typed file references below.
- `list_contacts` (class read): approved contacts only. `add_contact`,
  `edit_contact` and `delete_contact` (class write; edits and deletes wait for
  user approval). See [contacts](contacts.md).
- One tool per plugin-declared action, with its schema built from the declared
  fields. A provider feature never becomes core code.

Access levels: `read` (default: `list_contacts` and read actions), `read_write`
and `send`. Choosing the level is the approval.

The chat agent can use `channel_accounts` to see enabled channel account IDs,
names and whether sending is currently available. It reveals no settings,
secrets or contacts. `schedule_send` accepts a typed message and schedules the
adapter's fixed `send` operation as a one-shot timer; it cannot select a
plugin-declared action. It uses the timer's local-time resolver, with the
owner's saved zone as default (UTC when unset), IANA zone validation, daylight-saving gap rejection and an
explicit `first`/`second` choice for repeated times. The send adapter validates
the message and prepares any file snapshots before the timer is stored. The
schedule tool's message fields are derived from the adapter's send schema;
the chosen account's capabilities and approvals are checked by `Prepare`.

## Connection test

In Settings → Channels, each service (for example Email (SMTP)) has its own section and "Send a test" asks for an address and sends one short
message to it (a receive-only account such as Email (IMAP) only checks the login) (`POST /api/channels/{id}/test`). The user typing the address is the
approval, so no contact is created and the message is only logged. It works at
every access level, remembers the result for the status light, and reports
failures in plain words without secrets. Only the user can reach it.

## Message log

A message written by a worker remembers the chat the worker was started from
(`conversation_id`), so the chat and Review page can relate it to that conversation. Timer
sends have none. `GET /api/channel-messages` accepts `conversation_id` to filter.
Messages made by a timer instead record its id and the claimed occurrence's
original run time. The Review page links held scheduled messages to Timers.
For repeating sends, prior messages remain visible without preventing
cancellation of the next unlinked occurrence.
Message history and its file snapshots remain if the timer or account is deleted.

### The Mailbox

The Mailbox page files eligible messages into four boxes, filtered server-side by
`GET /api/channel-messages?box=inbox|sent|archive|trash`: **Inbox** (received
inbound mail), **Sent** (outbound mail sent, failed or with an uncertain
outcome), **Archive** (eligible mail filed away, both directions) and
**Trash** (eligible mail moved to the Trash). Held and quarantined mail
stay on the Review page only. Messages that are still sending or were
discarded are also ineligible for Mailbox actions. The plain listing without
`box` still reads the message log. The store applies box, status, plugin and
conversation filters before limiting a page, with an exclusive message-ID
cursor for older pages.

- **Archive** (`POST /api/channel-messages/{id}/archive`, `…/{id}/unarchive`)
  sets or clears `archived_at` (schema v90). Archiving is organizational
  only: archived mail stays visible to the agent and searchable. A repeated
  action or a trashed message answers 409.
- **Trash** (`POST …/{id}/trash`) sets `deleted_at`. Trashed mail leaves the
  agent's sight, the agent-facing listings and the search index at once (see
  [mail-search](mail-search.md)). For **inbound** mail the linked chat
  cascades: an unpublished Back Office chat — still in the system workspace
  with no user message and no visible assistant reply, the same rule the
  prune sweeper uses (see [workspaces](workspaces.md)) — is deleted through
  the same path as a user deletion, in the same transaction as the Trash
  move and search index removal; a busy chat answers
  409 and nothing is trashed. A promoted chat, a chat with a visible reply or
  any other linked chat is kept and only unlinked (`conversation_id`
  cleared). **Sent mail never cascades** and keeps its origin chat.
- **Restore** (`POST …/{id}/restore`) clears `deleted_at` and re-indexes
  accepted mail in the same transaction. The chat is not recreated; a
  message that is not in the Trash answers 409.
- **Delete forever** (`DELETE /api/channel-messages/{id}`) hard-deletes a
  message already in the Trash — anything else answers 409 — removing the
  row, its file snapshots (`channel_message_files` cascades) and its search
  rows in one transaction, then compacts the database so the deleted text
  does not linger in free pages (see [chat-deletion](chat-deletion.md)).
  Approval receipts are plain text references (`channel_messages:<id>`), not
  foreign keys, and survive.

## Contacts

The contact book is described in [contacts](contacts.md). Every recipient
becomes a contact detail that records the plugin. A new contact is
`pending` unless the user added it. Sending to anyone not `approved` holds the
whole message; the user approves the people on the Contacts page and releases
or discards the message on the Review page (or the chat's approval dialog).
Blocked contacts always refuse. Agents never see pending or
blocked contacts and cannot change a status. `is_approver` marks people whose
incoming requests the agent may carry out (the `approver` sender role under
Receiving).

This also applies to messages sent by a timer, so a scheduled message cannot
reach someone the user has not approved.

When a scheduled send is created, unknown recipients are registered as pending
contacts in the same transaction as the timer and any attachment snapshots.
Preparation makes no contact changes; it checks again during persistence that
no recipient became blocked. Approving a pending contact before the timer is
due does not send early. At the due time the adapter rechecks current contact
status, access and tool approval before sending or holding the message.

## Outgoing files

Each optional `attachments` entry has `source` (`library`, `attachment` or
`artifact`) and a string `id`. Paths and arbitrary bytes are rejected. Optional
`name`, `mime`, `size` and `sha256` bind a request to expected metadata; the
adapter resolves the original and computes its digest itself. Processed-only
or unavailable historical originals cannot be sent.
Models sometimes send `recipients` or `attachments` as a string holding JSON
text. The adapter unwraps such a string into the array, then validates it as usual.
Workers have no tool to list the Library and can read only files handed to
them at spawn, but they can attach a Library
original by ID when the chat agent provides that ID. The file contents do not
need to be copied into the worker brief or message body.

The limits are **8 files, 20 MiB per file and 20 MiB total**, measured before
MIME encoding. A provider may impose a lower limit; base64 adds about a third
to the transfer size. Review lists the exact filenames, byte counts and media types.
Message creation stores the metadata and immutable bytes in one transaction.
Timer creation likewise pins metadata and stores snapshots atomically with the
timer. Before transport the adapter rechecks current source availability,
metadata, digest, limits, contacts, access level and plugin/tool approval.
A missing or changed source stops the send; it is never silently replaced.
Create a new request to approve changed content.
Scheduled sends keep the complete validated message payload with the resolved
attachment metadata in the timer; message text is not truncated to fit.

Held messages also recheck current access and approval when released. Lowering
access, disabling an account or revoking approval stops their delivery.
Snapshots remain in the message history; discarding or an uncertain result
never starts a replacement send.

Contacts and the message log are kept when the instance or plugin is removed.
Everything else of the plugin is deleted.

## Message states

`held`, `sending`, `sent`, `failed`, `uncertain`, `discarded`. A timeout, or a
plugin reply of `chan_uncertain:`, means the message may have been delivered; it
is marked `uncertain` and never retried automatically. A repeated idempotency key
returns the earlier result without sending again. A message left `sending` by a
stopped process becomes `uncertain` at the next start.
The timer projection maps adapter error types to fixed, safe guidance.
Disabled accounts remain distinct from revoked access or plugin approval,
including changes rechecked at runtime handoff and during attachment transport.
It does not show provider replies or historical timer error text.
For scheduled sends, the adapter reports the stored message outcome and its
occurrence association to the timer service; it does not pass plugin output
into the notification.
Automated scheduled-send tests use an in-process fake server and exercise the
timer, adapter and plugin together; they do not send to an external account.

## Plugin contract

Operations receive `{settings, ...}` and throw errors with a prefix the adapter
maps: `chan_auth:`, `chan_rejected:`, `chan_unsupported:`, `chan_malformed:`,
`chan_rate_limited:`, `chan_server:`, `chan_uncertain:`, `chan_invalid:`.
Everything a tool returns to a worker is framed as untrusted external content,
and so is an error whose text quotes the provider: the worker sees the error
inside the same frame, never as bare provider words. The full bounded detail
stays in the message log and call log for the user. Errors from `Perform`, the
core path a timer fires, are returned unframed on purpose: the timers layer
classifies them by error type into fixed, public-safe guidance and never shows
or stores the raw error text (see Message states).
`send` receives `{recipients, subject, body, idempotency_key, settings}` (plus
`reply_ref` for a [reply](#replies)) and returns `{provider_ref}`. An action receives `{args, settings}`. An action marked
`schedulable` may be run by a [timer](timers.md).

For attachments the plugin receives `attachments: [{token, name, mime, size}]`.
Tokens authorize only that call's approved snapshots; they are not source ids
or paths. The socket helper writes bounded base64 slices without putting file
bytes into JavaScript memory (see [plugin runtime](plugin-runtime.md)).
Adding attachment support during a plugin upgrade requires renewed approval.
If the plugin build changes after a file send is validated, transport stops
rather than passing those files to the replacement build.

## Receiving

A plugin with an `inbound` block can receive messages. A core loop runs for each
enabled account: it calls the plugin's `fetch`, stores each message, asks the
[guardian](guardian.md) for a verdict, and either quarantines it or accepts it.
If the plugin has `watch`, the loop calls it between fetches so it can wait for
news (for example IMAP IDLE); otherwise it polls every few minutes. Errors back
off up to five minutes.

- When a message is accepted or released from Review, the core opens a new chat with an *event*
  ([inbox](inbox.md#events)) named after the sender's address; the agent
  handles it and tells the user only when needed. The chat is a fresh working
  chat in the system-owned [Back Office](workspaces.md#the-back-office-workspace)
  workspace, which the user never sees: a reply the agent writes there is
  stored but never delivered, so the agent reaches the user with `message_user`
  or by replying through the channel. Acceptance, indexing, the chat, its event
  and its link back
  to the message commit together. The agent wakes only after commit. If
  the trigger fails, a new message can be fetched again and a released
  message stays in Review with no approval receipt recorded. Deleting a
  chat unlinks it from the mail log. Outbound messages keep the chat their
  agent wrote them from when moved to the Trash.
- **Delivery state**: `get_message` reports `delivered_to_user` — whether the
  linked Back Office working chat is marked `user_delivered` (a `message_user`
  chat or a sent reply already happened there; schema v98). A send that was
  written from a Back Office chat sets the flag in the same transaction as its
  `sent`/`uncertain` status. The bell stays quiet for Back Office activity,
  except that a run in a mail-linked working chat that ends with a visible
  reply while nothing was ever delivered rings the bell once, pointing at the
  chat, so the reply cannot stay invisible (see
  [workspaces](workspaces.md#the-back-office-workspace)).
- `fetch` receives `{cursor, max, settings}` and returns
  `{cursor, messages: [{id, from: {name, identifier}, subject, body, thread_id,
  reply_ref, date}], more}`. The cursor is stored only after the batch is saved.
- `watch` receives `{cursor, wait_seconds, settings}` and returns `{changed}`.
  With `wait_seconds` 0 it only checks the login (the connection test).

Rules the adapter enforces, whatever the plugin says:

- Mail is untrusted. The chat that tells the agent about a new message holds only
  its id and the sender's address, never the subject or body. The agent reads
  accepted mail with `list_messages` and `get_message`; the result is marked as
  untrusted. Approved workers may call these tools when granted them. Worker
  calls recheck the instance's current plugin digest approval as well as enabled
  state, access level and stored tool approval. Core operations also recheck
  plugin approval, enabled state, access level and stored tool approval.
- Accepted mail is also searchable with the `email` area of `search` ([search.md](search.md), [mail-search.md](mail-search.md)), under the same access rules.
- A quarantined message is invisible to the agent. The user can release it,
  discard it or block the sender on the Review page.
- Blocking a sender also hides accepted historical mail from message listing,
  direct reads and reference cards. Unblocking restores accepted mail without
  releasing messages still in quarantine.
- A sender never seen before becomes a pending contact. Only mail from an
  *approved* contact reaches the agent; anything else is quarantined ("sender
  not approved yet") even if the guardian finds it clean, because the guardian
  judges content, not who wrote it. Approving the contact lets later mail through. If mail is waiting
  only for that approval, the Contacts page offers to release it with the approval
  (`GET /api/details/{id}/held`, then `PUT /api/details/{id}` with `release_held`).
  Mail the guardian flagged is never released this way; use the Review page. A blocked sender's mail
  is dropped. If no guardian model is set, or the guardian fails, mail is
  quarantined.
- At most 500 messages wait in quarantine; fetching pauses until the user acts.
- An account adds at most 200 unapproved senders by receiving mail; mail from further new senders is dropped and logged as discarded.

- The core tells the agent who wrote each accepted message (`sender_role` in
  `list_messages` and `get_message`, and in the event note): `approver`, `contact` or
  `unapproved` (released once by the user). The role comes from the contact
  book, never from the message. The agent carries out requests only from an
  approver. For a plain contact it may answer a simple question without sharing
  anything private; for an unapproved sender it does not reply or act, and tells
  the user. Replies to people who are not approved are also held by the send
  rules. This is guidance to the model plus the send gate, not a hard guarantee.
- A plugin may report `auth: {spf, dkim, dmarc}` (each `pass`, `fail` or `none`)
  with a fetched message. The core reads it as: *verified* when DMARC passes, or
  both SPF and DKIM pass; *failed* when DMARC fails, or both SPF and DKIM fail;
  otherwise unknown. Failed mail is quarantined even from an approved contact
  and is never released by approving the sender. An approver's address that is
  not verified (including a plugin that reports nothing) gets the role
  `approver_unverified` and is treated as a plain contact. The result is shown to
  the guardian, the agent (`sender_checks`) and on the Review page. These are the
  provider's checks; they are only as good as the provider and cannot prove who
  typed the message.

On the Review page a quarantined message has **Approve**, **Reject** and **Block
sender**. For a pending sender, "Add to trusted contacts" approves the contact
as well and releases their other waiting mail; a warning explains that future mail
will reach the agent automatically and that it can be undone on the Contacts page.

Extra states: `quarantined` and `received`.

## Replies

A plugin that sets `replies: true` lets the agent answer in an existing
conversation: `send` takes an optional `in_reply_to` (the id of a received
message). A receiving plugin may report an opaque `reply_ref` with each message;
the adapter stores it, never reads it, and hands it back to the sending plugin as
`reply_ref`. The adapter checks that the message was received (not quarantined),
belongs to this account or one in the same `pair_group`, and fills in `Re: ` and
the original subject when the subject is empty. The link survives a hold for
approval. Mail received before this existed has no reference, so replies to it
fall back to the subject.

## The `smtp` plugin

Optional; install it in Settings → Plugins. It sends email with a plain-text body and optional file attachments over SMTP
with implicit TLS (port 465) or STARTTLS (587) and AUTH PLAIN. Plain connections
are impossible. The password is written into the AUTH command by the core and is
never visible to plugin code. Non-ASCII subjects and display names use RFC 2047
encoded words of at most 72 characters (RFC 2047 allows 75), split at UTF-8 character boundaries and
folded across header lines. Subjects cannot contain line breaks, and all bytes
of the body are base64 encoded. It declares `replies` and
sets `In-Reply-To` and `References` from the reference (only well-formed message
ids, at most ten). A refused recipient stops
the whole message. If the connection fails after the end-of-message marker, the
result is `uncertain`. After the message terminator, only the supported `250`
reply records acceptance. Explicit 4xx/5xx replies record failure; unexpected
replies, including other 2xx/3xx codes, record `uncertain` rather than inviting
a resend.

Attachments use `multipart/mixed`, RFC 2045 base64 lines (at most 76 characters),
RFC 2046 boundaries and RFC 2231 UTF-8 filenames. Bytes are streamed in bounded
host-side chunks under unchanged runtime memory and socket limits. Bcc addresses
appear only in the SMTP envelope, never message headers. Failure while writing
the final marker or awaiting an acknowledgement is treated conservatively;
uncertain sends must be checked, not automatically retried.

## Calendar invitation mail

A plugin that declares `calendar_mail: true` and `sender_setting` (see
[plugin metadata](plugin-metadata.md)) can send calendar invitations.
`Client.InvitationSender` checks the instance can send now and returns its sender
address; `Client.SendInvitation` sends one `multipart/alternative` message (text and
`text/calendar` with the METHOD) to approved contacts only, once per idempotency
key. Blocked recipients fail with `ErrBlocked`, pending ones with
`ErrPendingContact`. It needs the `send` class and an enabled, approved account.
Adding `calendar_mail` in a plugin upgrade asks the user to approve "send calendar
invitations by email". The calendar reaches this through an interface wired in `internal/app`.

## The `imap` plugin

Optional; install it in Settings → Plugins. It receives email from an IMAP server
over TLS or STARTTLS and is receive only. It reads with EXAMINE and BODY.PEEK, so
it never marks mail as read, moves or deletes it. It reports each message's sender checks from the server's own
`Authentication-Results` header (the topmost one; if your provider adds none, every
check is `none`) and its
References chain plus its own id as `reply_ref`, keeping the newest ids. The first run records where the
mailbox ends and only fetches newer mail; a change of the server's UIDVALIDITY
starts over from there. It decodes common encodings, names attachments without
including their content, and reads at most 256 KiB of each message. The password
is written into the LOGIN command by the core. The setting *How strict to be with new mail*
lets the user choose what is quarantined (see [guardian](guardian.md)). Incoming file
ingestion is not supported. Message
text is read byte for byte, so raw 8-bit bodies decode correctly for UTF-8, ASCII,
ISO-8859-1/15 and Windows-1252; other charsets are read as UTF-8 and may show
replacement characters. It pairs with `smtp` (`pair_group: email`).
