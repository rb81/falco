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
- `list_contacts` (class read): approved contacts only.
- One tool per plugin-declared action, with its schema built from the declared
  fields. A provider feature never becomes core code.

Access levels: `read` (default: `list_contacts` and read actions), `read_write`
and `send`. Choosing the level is the approval.

## Connection test

In Settings → Channels, "Send a test" asks for an address and sends one short
message to it (`POST channels/{id}/test`). The user typing the address is the
approval, so no contact is created and the message is only logged. It works at
every access level, remembers the result for the status light, and reports
failures in plain words without secrets. Only the user can reach it.

## Contacts

Every recipient becomes a contact linked to the plugin. A new contact is
`pending` unless the user added it. Sending to anyone not `approved` holds the
whole message; the user approves the people and releases or discards it in
Settings → Channels. Blocked contacts always refuse. Agents never see pending or
blocked contacts and cannot change a status. `is_approver` marks people who may
approve things for the user (used by later features).

This also applies to messages sent by a timer, so a scheduled message cannot
reach someone the user has not approved.

Contacts and the message log are kept when the instance or plugin is removed.
Everything else of the plugin is deleted.

## Message states

`held`, `sending`, `sent`, `failed`, `uncertain`, `discarded`. A timeout, or a
plugin reply of `chan_uncertain:`, means the message may have been delivered; it
is marked `uncertain` and never retried automatically. A repeated idempotency key
returns the earlier result without sending again. A message left `sending` by a
stopped process becomes `uncertain` at the next start.

## Plugin contract

Operations receive `{settings, ...}` and throw errors with a prefix the adapter
maps: `chan_auth:`, `chan_rejected:`, `chan_unsupported:`, `chan_malformed:`,
`chan_rate_limited:`, `chan_server:`, `chan_uncertain:`, `chan_invalid:`.
`send` receives `{recipients, subject, body, idempotency_key, settings}` and
returns `{provider_ref}`. An action receives `{args, settings}`. An action marked
`schedulable` may be run by a [timer](timers.md).

## The `smtp` plugin

Optional; install it in Settings → Plugins. It sends plain-text email over SMTP
with implicit TLS (port 465) or STARTTLS (587) and AUTH PLAIN. Plain connections
are impossible. The password is written into the AUTH command by the core and is
never visible to plugin code. Subject and names are encoded so they cannot add
headers, and all bytes of the body are base64 encoded. A refused recipient stops
the whole message. If the connection fails after the end-of-message marker, the
result is `uncertain`.
