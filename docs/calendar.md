# Calendar adapter

`internal/calendar` lets workers read and change events in a calendar account.
Plugins that declare `adapter: calendar` implement it. The adapter never names
a plugin: it finds them by adapter, and passes the account's non-secret settings
to the plugin as declared in the plugin's own settings list. The bundled `caldav`
plugin (`internal/bundled/caldav.js`) is optional; install it in Settings, Plugins.
Uninstalling it removes its accounts, secrets, tool approvals and skill.

## How it is put together

| Layer | Owns |
| --- | --- |
| Plugin (such as `caldav`) | Talking to one kind of server. Runs in the [plugin runtime](plugin-runtime.md). |
| Adapter (`calendar`) | The fixed tool list, input checks, access rules, error mapping and result framing. |
| Instance | One account: name, URL, user name, password, access level, on/off. The name can be changed later (Rename); the id and tool names stay fixed. |

The plugin is the functionality; the instance is the settings and access for
one account. A user can add several accounts that share one plugin.

## Access levels

Levels are defined per adapter (`pluginmeta/access.go`) and chosen per instance
in Settings → Calendars. Each tool belongs to a risk class (read, write,
delete) and a level allows a set of classes.

| Level | Tools |
| --- | --- |
| `read` (default) | `list_calendars`, `list_events`, `get_event`, `list_changes` |
| `read_write` | the above, `create_event`, `update_event` |
| `full` | the above, `delete_event` |

**Choosing a level is the approval.** The adapter, not the remote server,
defines the tools, so there is nothing to review per tool. `Sync` records
exactly the tools the level allows and approves them in
[tool policy](tool-policy.md). On every call `Execute` re-checks that the
instance is enabled, that its current level still contains the tool (same
version and definition) and that the stored approval exists. Lowering the level
therefore blocks calls at once, even before `Sync` runs. A held action
re-checks the same things when it is released, so a revoked approval or a
lowered level stops it too. The level is stored in
the `instance_access` table (schema v14).

Other adapters decide for themselves. MCP keeps per-tool approval.

## Tools

Tool names reach the model as `<instance>__<tool>` plus a short hash suffix
(see `workertools.Alias`).

- `list_calendars`: calendars with `id`, `name`, `description`.
- `list_events`: `calendar_id`, `start`, `end` (at most 400 days), `limit`
  (default 50, at most 200).
- `get_event`: `id`; returns the event and its `etag`.
- `list_changes`: `limit`; what the background refresh noticed (see
  [Invitations and refresh](#invitations-and-refresh)). Read level.
- `create_event`: `calendar_id`, `title`, `start`, `end`, optional `timezone`,
  `location`, `description`, `recurrence`, `status`, `attendees`
  (`[{email, name}]`, at most 50). The result is the event as the server stored
  it, with the id the server actually used: some servers file a new object
  under a name derived from its UID rather than the requested address, and the
  plugin finds it and returns the real id instead of failing.
- `update_event`: `id`, partial `changes`, optional `etag`. Changing `start` or
  `end` needs both. An empty string clears an optional field. `attendees`
  replaces the whole list.
- `delete_event`: `id`, optional `etag`.

**Write times are never guessed.** On `create_event` and `update_event`,
`start` and `end` must be RFC 3339 with a UTC offset (`2026-12-22T10:00:00+04:00`
or `...T06:00:00Z`), an all-day date (`2026-12-24`), or a local time together
with the `timezone` parameter (an IANA zone such as `Asia/Dubai`), which the
adapter resolves into the same wall clock with its correct offset — DST
included. A local time with neither offset nor zone is refused with a
validation error; an offset together with a zone is refused as ambiguous. The
rules sit in the tool schema's parameter descriptions, not only in prose. After
every write the adapter compares the requested instant with the stored one and
fails loudly (naming both times and the event id) when they differ, so a server
or plugin that writes the wrong instant cannot report success. Search ranges in
`list_events` keep the looser reading: a local time there is read as UTC,
which is harmless for a filter.

Events carry `organizer` and `attendees` in each reply (response is
`needs_action`, `accepted`, `declined`, `tentative` or `delegated`). The calendar only
creates, changes and deletes invitations; it does not handle invitations the
user receives, which the user answers in their own calendar app.

## Invitations and refresh

The agent never emails invitations. When an action has attendees, the adapter
does it, under these rules (all in `internal/calendar`, no vendor named):

- **Switch.** "Invite attendees" per calendar, on by default. Off: an action with
  attendees is refused. Events without attendees always work.
- **Contacts.** Every attendee the action sends to must be an approved
  [contact](contacts.md). An unknown address becomes a pending contact and the
  action is **held** (`calendar_actions`). The user is prompted at once in the
  shared approval dialog ("Approve and invite", or Discard; API
  `/api/calendar-invites`). Approving approves the attendees and the action
  runs by itself, once. Approving the address on the Contacts page works too. A **blocked** contact stops the action with a warning
  to the agent, and later also blocks a held action. Removed attendees are
  exempt. A newer action on the same event replaces the held one. Held actions
  are dropped after 30 days. A restart turns an action that was running into
  `uncertain`; it is never run again by itself.
- **Who sends.** If the CalDAV server schedules itself (it advertises
  `calendar-auto-schedule` in the DAV header or names a schedule inbox or outbox,
  and the user's address is known: a `mailto:` address it lists, else a login that
  is an email address) it sends the
  invitations and the organizer is that address. The check looks for the user's
  principal at the server root when the configured URL points straight at a
  calendar collection, which names no principal. Otherwise, when the user picked
  a mail account for the calendar (off by default), the adapter mails a
  `text/calendar` REQUEST or CANCEL through the mail adapter
  (`channel.Client.SendInvitation`) and the organizer is that account's sender
  address. With neither, the action fails and Settings shows a warning. If the
  detection is wrong, the user can set "Calendar server sends invitations" to
  Yes or No (`server_mode`; default Detect automatically).
  Only events the user organizes are gated or sent.
- **Mail route limits.** Removing an attendee does not send them a cancellation.
  Only the main event's attendees are handled.
- **Dropped attendees.** Some servers rewrite `ORGANIZER` to the account
  address and drop `ATTENDEE` lines on a write. When a create or update comes
  back without attendees that were requested, the result carries a `warning`
  naming them and `invitations` says `NOT sent: the server dropped the
  attendees`; the action is never reported as invited. A held action that ends
  this way is recorded as failed with the same detail.
- **Ownership.** Only the organizer's events are gated or sent. The organizer
  check compares the event's `ORGANIZER` with the address the server uses for
  the user and with the chosen mail account's sender; when no address is known
  yet it re-checks with the server before refusing. A reply that names no
  `ORGANIZER` leaves ownership unverifiable from the event alone. The event
  then counts as the user's own only when:
  - the server sends the invitations itself (it rejects attendee changes on
    events the account does not organize), or
  - the adapter recorded creating that event — every successful `create_event`
    records the id the server actually used, and the record is dropped when
    the event is deleted or a refresh notices it gone, so a reused id inherits
    nothing.

  Otherwise the event is treated as someone else's: attendee changes are
  refused and no invitation or cancellation is mailed for it. Events created
  before this record existed count as someone else's until they are recreated.
  A refusal is its own error (`only the organizer can change the attendees`),
  not an arguments error.
- **Refresh.** Each enabled calendar is re-read every 5 minutes by default
  (60 s to 24 h, user setting) over the next 60 days. Changes made elsewhere are
  written to `calendar_changes` (removed or changed events, attendee replies,
  results of held actions) for `list_changes`. Refresh only reads, so a held
  change is never overwritten. The first read records nothing.

Settings, actions, the refresh cache and change notes are in schema v74; the
record of events the integration created is in schema v78.

Times are `YYYY-MM-DD` (all-day, end exclusive), local `YYYY-MM-DDTHH:MM:SS`
(optionally with an IANA `timezone`), or UTC/offset forms. Ids are server paths
and are checked strictly: a segment that is `.` or `..` is refused in any form,
including percent-encoded (`%2e%2e`), and so is a segment whose escapes are
malformed or decode to a path separator. Limits: title 500, location 500,
description 8 KiB. A stale `etag` gives a conflict error instead of overwriting.

## Untrusted data

Everything a server returns is validated and size-limited, then framed as
external data for the worker, never as instructions. The password is held by the
core: the plugin never sees it. The core builds the `Authorization: Basic`
header from the `basic_user` field of the secret header binding.

Server-derived text shown on the web pages — invitation action `detail`, `args`
and `summary`, and the calendar's `refresh_error` and `organizer` — is redacted
with the known-secret redactor before the listing serves it, so a secret echoed
in a server reply does not reach the page.

## Calendar plugins

Two bundled plugins ship for the calendar adapter. The generic **CalDAV**
plugin (`caldav`) talks CalDAV with a user name and password. The native
**Zoho Calendar** plugin (`zoho-calendar`) talks Zoho's own REST API through
the core [OAuth broker](plugin-metadata.md#oauth-broker), so events are created
as the account and Zoho sends the invitations itself — the CalDAV path cannot
do that (see the provider notes below). Google and Outlook native plugins are
planned on the same broker.

### The CalDAV plugin

Settings: `url`, `username`, `password`. The plugin finds the account's
calendars (principal, home set, then calendars) or uses the URL directly when it
points at one calendar. Writes keep unknown properties and alarms and use
`If-Match` / `If-None-Match`.

Servers differ, and the plugin copes with two common cases. Zoho answers an
event query with only addresses and etags, so the plugin fetches the event data
with `calendar-multiget` (50 at a time). Fastmail has nothing at its bare
address, so when the configured URL is just a server address that returns 404,
the plugin retries at `/dav/principals/user/<user name>/`.

Known limits:

- Redirects are not followed ([HTTP egress](http-egress.md)); use the real
  CalDAV address, not `/.well-known/caldav`.
- Recurring events are returned once, as the master event with its rule, and
  some servers return the master even when no occurrence falls in the queried
  range: read the rule and the start before acting on a listed event.
- A timezone is written as a `TZID` without a `VTIMEZONE` block.
- Attendees are read and written on the master event only. Version 1.1.0 adds
  the `scheduling` and `invitation_ics` operations and `SEQUENCE`, `ORGANIZER`
  and `ATTENDEE` handling; version 1.1.2 returns the stored event when a server
  files it under a UID-derived name and finds the principal at the server root
  when the URL points at a collection; version 1.1.3 keeps the wall clock and
  `TZID` when the adapter sends a local time resolved against its zone, so
  recurring events stay local across DST.
- Range bounds in `list_events` treat date-only and local times as UTC (a
  range is only a filter); write times follow the strict rule above.
- Some servers rewrite `ORGANIZER` to the account address and drop `ATTENDEE`
  lines on a write (Zoho does); the adapter reports this as a warning instead
  of claiming the invitations went out (see
  [Invitations and refresh](#invitations-and-refresh)).
- Core flows are tested against a fake server; the provider notes below come
  from live accounts.

### The Zoho Calendar plugin

Settings: `client_id`, `client_secret` (from a Zoho API Console server-based
application with the scopes the plugin declares), `accounts_url` and `api_base`
(regional data-centre hosts), an optional `calendar_id` to restrict the
account to one calendar, and an optional `account_email` (your Zoho address,
used only to recognize your own events). The account connects through the
OAuth broker: press Connect on the account card and sign in at Zoho; the
browser returns to Falco by itself (register the redirect URL the card shows
with Zoho when creating the client). The plugin maps the adapter's operations onto Zoho's
REST API (`GET/POST/PUT/DELETE /api/v1/calendars/...`); ids are adapter-safe
paths that encode the Zoho calendar and event UIDs. Its `scheduling` operation
reports `sends: true` with the `account_email` address when set, so the
adapter's invitation gate runs and Zoho sends the invitations itself.

Known limits:

- Recurrence rules and event status are not mapped: recurrence and status
  writes are refused, and listed events do not show their rule.
- Attendee names are not written (Zoho takes addresses only); replies are read.
- All times are normalized to UTC. Write times always carry an offset or are
  date-only: the adapter resolves the `timezone` parameter into the offset
  before the call (10:00 with `Asia/Dubai` is written as 06:00Z), and a bare
  local time is refused rather than read as UTC.
- The organizer is read from the event JSON (Zoho names it per event). No
  Accounts profile call is made anywhere: that endpoint needs the extra
  `aaaserver.profile.READ` scope, and the calendar scopes alone are enough
  because Zoho's API enforces organizer-only attendee changes itself. When
  `account_email` is empty the adapter trusts the server as the authority on
  ownership; when it is set, the adapter can also refuse attendee changes on
  events organized by someone else before calling Zoho. The Connect consent
  URL carries `prompt=consent`, which forces Zoho to show the consent screen
  again instead of silently reusing an older grant.
- Tested against a fake Zoho server, not the live API.

Provider notes (checked December 2026): Fastmail works with
`https://caldav.fastmail.com/` and an app password (the user name is your full
Fastmail address). Zoho Calendar offers CalDAV at
`https://calendar.zoho.com/` (the domain depends on your data centre; the user
name is your Zoho email; use an app password with two-factor sign-in). Against
a live Zoho account: new objects are filed under a name derived from their UID
(the requested address is answered with an empty 200 reply), `ORGANIZER` is
rewritten to the account address and `ATTENDEE` lines written over CalDAV are
dropped, so invitations on Zoho must go by the mail route and writes with
attendees come back with the dropped-attendees warning; recurring masters are
returned even when no occurrence falls in the range; and the user's principal
is named at the server root, not at the calendar address. Google Calendar's
CalDAV needs OAuth, which Falco does not have yet. Outlook.com CalDAV support
is unconfirmed. OAuth-based native plugins are planned.

## Web API

`GET/POST /api/calendars`, `PUT/DELETE /api/calendars/{id}`,
`POST /api/calendars/{id}/test` (also re-checks whether the server sends invitations),
`DELETE /api/calendars/{id}/actions/{action}` (discard a held action). `PUT` also
accepts `invite_enabled`, `mail_instance_id` and `refresh_seconds`. See [web](web.md). The password is write-only.
The result of the latest connection test (with its time) is stored in
`instance_health` (schema v15) and shown as "Last checked …" after a restart.

## Embeddings later

Calendar results go through the normal result store and its chunks
(`result_chunks` with full-text search). A future embeddings adapter can index
those chunks for every plugin without any calendar change.

## Tests

`go test ./internal/calendar` runs the adapter and plugin against an in-memory
CalDAV server: sync per level, a full create/update/delete lifecycle, access
enforcement, conflicts, invalid arguments, hostile replies and credential
secrecy, plus invitations (server and mail routes, held then sent once, blocked,
switch off, supersede, expiry, refresh notes, organizer-less events on both
routes, creation marks and their cleanup on delete and refresh, a held action
whose tool approval was revoked) and the server quirks listed above
(UID-derived object names, a principal named only at the server root,
dropped attendees, array arguments sent as strings). The Zoho Calendar plugin
runs through the same adapter against fake Zoho REST and Accounts servers,
including the OAuth broker's consent, exchange and Bearer injection. `internal/app` has an API test for the account endpoints.