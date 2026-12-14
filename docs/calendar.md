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
| `read` (default) | `list_calendars`, `list_events`, `get_event` |
| `read_write` | the above, `create_event`, `update_event` |
| `full` | the above, `delete_event` |

**Choosing a level is the approval.** The adapter, not the remote server,
defines the tools, so there is nothing to review per tool. `Sync` records
exactly the tools the level allows and approves them in
[tool policy](tool-policy.md). On every call `Execute` re-checks that the
instance is enabled, that its current level still contains the tool (same
version and definition) and that the stored approval exists. Lowering the level
therefore blocks calls at once, even before `Sync` runs. The level is stored in
the `instance_access` table (schema v14).

Other adapters decide for themselves. MCP keeps per-tool approval.

## Tools

Tool names reach the model as `<instance>__<tool>`.

- `list_calendars`: calendars with `id`, `name`, `color`, `read_only`.
- `list_events`: `calendar_id`, `start`, `end` (at most 400 days), `limit`
  (default 50, at most 200).
- `get_event`: `id`; returns the event and its `etag`.
- `create_event`: `calendar_id`, `title`, `start`, `end`, optional `timezone`,
  `location`, `description`, `recurrence`, `status`.
- `update_event`: `id`, partial `changes`, optional `etag`. Changing `start` or
  `end` needs both. An empty string clears an optional field.
- `delete_event`: `id`, optional `etag`.

Times are `YYYY-MM-DD` (all-day, end exclusive), local `YYYY-MM-DDTHH:MM:SS`
(optionally with an IANA `timezone`), or UTC/offset forms. Ids are server paths
and are checked strictly. Limits: title 500, location 500, description 8 KiB.
A stale `etag` gives a conflict error instead of overwriting.

## Untrusted data

Everything a server returns is validated and size-limited, then framed as
external data for the worker, never as instructions. The password is held by the
core: the plugin never sees it. The core builds the `Authorization: Basic`
header from the `basic_user` field of the secret header binding.

## The CalDAV plugin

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
- Recurring events are returned once, as the master event with its rule.
- A timezone is written as a `TZID` without a `VTIMEZONE` block.
- No attendees or invitations.
- Range bounds treat date-only and local times as UTC.
- It was tested against a fake server only, not real providers.

Provider notes (checked December 2026): Fastmail works with
`https://caldav.fastmail.com/` and an app password (the user name is your full
Fastmail address). Zoho Calendar offers CalDAV at
`https://calendar.zoho.com/` (the domain depends on your data centre; the user
name is your Zoho email; use an app password with two-factor sign-in). Google
Calendar's CalDAV needs OAuth, which Falco does not have yet. Outlook.com CalDAV
support is unconfirmed. OAuth-based native plugins are planned.

## Web API

`GET/POST /api/calendars`, `PUT/DELETE /api/calendars/{id}`,
`POST /api/calendars/{id}/test`. See [web](web.md). The password is write-only.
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
secrecy. `internal/app` has an API test for the account endpoints.
