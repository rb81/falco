# Web server and application (`internal/web`, `internal/app`, `cmd/falco`)

*Developer notes. If you only want to use Falco, read the [README](../README.md).*

`cmd/falco` is the program. `internal/app` wires every component together.
`internal/web` serves the JSON API and the built-in web page (plain HTML, CSS
and JavaScript embedded in the binary; no CDN, no external requests).

## Running

```sh
go run ./cmd/falco                      # http://127.0.0.1:8484
go run ./cmd/falco -data ~/falco-data   # choose the data directory
```

| Flag | Meaning |
| --- | --- |
| `-data` | Data directory (default `~/.local/share/falco`, mode 0700). |
| `-listen` | `host:port` (default `127.0.0.1:8484`). A malformed address or port stops the start with a clear message. |
| `-origin` | Public origin, e.g. `https://falco.example`. An explicit HTTPS origin is required off loopback and in proxy mode. |
| `-tls-cert`, `-tls-key` | TLS files. Supply both for direct HTTPS; required off loopback unless `-behind-proxy` is set. |
| `-behind-proxy` | Serve plain HTTP to a trusted TLS-terminating reverse proxy. Requires an explicit HTTPS `-origin` and forbids either TLS file. |
| `-proxy-ip` | Accept connections from this single reverse proxy TCP peer IP instead of loopback peers. Only valid with `-behind-proxy`. |
| `-embed-server`, `-embed-server-sha256` | Serve a pre-built embedded web UI instead of the built-in one; the SHA-256 pin must match. |

The binary carries a release version stamped at build time
(`go build -ldflags "-X main.version=vX.Y.Z"`); development builds report
`dev`. `GET /api/version` reports it and Settings > Advanced shows it in the
Restart card, where a later update check will compare it against the newest
release.

On first visit the page asks for an administrator password (15 characters or
more). Setup works once; later visits show the login form.
Stop with Ctrl+C: new requests stop, running work gets a short grace period.

The UI can also restart the process itself (`POST /api/restart`, session and
CSRF like every mutation; buttons on the staged-restore notice and in
Settings > Advanced). After the graceful shutdown the process re-execs itself
on Linux — same pid, same arguments — so startup runs again and applies any
staged restore; `GET /api/status` carries a `started` timestamp the page
watches to know the new process is up. The shutdown is bounded: the HTTP
drain waits at most 10 seconds and the background loops at most 10 more, and
blocked socket reads (a mail watch can sit in one for minutes) abort as soon
as the shutdown context is cancelled, so a restart never waits out a loop.
Off-Linux, or if the re-exec fails, the process exits with status 75 so a
supervisor (a systemd user unit or wrapper script) can start it again, and
the page tells the owner to start Falco the way they usually do.

## Security model

- Loopback by default. Without proxy mode, a non-loopback address requires
  direct TLS and an explicit HTTPS origin.
- Every `/api/*` request needs the marker header `X-Falco-Request: 1` (or the
  file-link allowlist below). If present, `Origin` must match the configured
  origin and `Sec-Fetch-Site` must be `same-origin` or `none`. Requests other
  than GET and HEAD require `Origin`; mutations on a session also require
  `X-Falco-CSRF`. All endpoints except `auth/setup`, `auth/login` and
  `auth/state` need a valid session cookie. The `Host` header must match the
  configured origin.
- Plain same-origin GET file links cannot carry the marker header, so a fixed
  allowlist serves them without it — artifacts, attachments, Library content,
  card frames and backup downloads. Each still needs the session cookie and a
  `Sec-Fetch-Site` of exactly `same-origin`, so a cross-site page cannot
  trigger or read them.
- JSON bodies must be `application/json`, have no unknown fields, and stay
  under the size limit (413 otherwise). Endpoints that legitimately carry
  large payloads use fixed per-path limits that override the configured
  global `MaxBodyBytes`: the plugin upload, conversation attachments, library
  files, owner file transfers, backup restore upload, and the timer replacement preview and confirm
  (30 KiB for the preview, the 64 KiB argument limit plus 4 KiB for the
  confirmed replacement; see [timers](timers.md)).
- Responses carry a strict CSP (`default-src 'none'`, scripts, styles, images
  and connections from this origin only; no inline script or style), `nosniff`, `no-referrer`, frame denial and `no-store` for API data.
- Text from the API (model output, tool output, worker logs) is passed through
  the live redactor and is shown with `textContent` only. Tool and worker text is
  marked untrusted in the UI.
- Provider and Exa keys are write-only: the API reports only whether one is set.

### Reverse proxy

For a proxy on the same host, leave `-listen` on loopback:

```sh
falco -behind-proxy -origin=https://falco.example
```

The proxy must terminate TLS, serve the configured public origin over HTTPS
only, and forward plain HTTP to Falco. It must preserve the public `Host`
(including any non-default port), the browser's `Origin`, and the usual API
headers and cookies. Falco still checks Host, Origin, the marker header, the
session and CSRF as it does with direct HTTPS. Secure session cookies and
HSTS still apply at the public HTTPS origin. They do not encrypt the backend
connection: the proxy can see passwords and session cookies, so keep the proxy
and its connection to Falco private and trusted.

Falco checks the socket peer IP, not `Forwarded` or `X-Forwarded-*` headers.
Those headers, like Host and Origin, can be forged by a direct HTTP client.
Proxy mode accepts loopback peers by default even on a non-loopback bind.
If the proxy connects from elsewhere, bind to a private interface and set
`-proxy-ip` to the source IP Falco sees; only that IP is accepted. Do not expose
the HTTP listener directly. A peer IP is not proof of proxy identity: anyone
who can connect from a permitted address is treated as the proxy. Keep
untrusted clients away from first-run setup until you create the administrator.

Omitting `-origin` or supplying a non-HTTPS origin fails with
`-behind-proxy requires an explicit https -origin`. Supplying either local TLS
file fails with `-behind-proxy cannot be used with -tls-cert or -tls-key`.
`-proxy-ip` without proxy mode fails with `-proxy-ip requires -behind-proxy`;
a hostname, address range or other invalid peer fails with
`-proxy-ip must be a single unicast IP address without a zone`.

## Owner files

The Files page browses one enabled file account at a time and offers upload,
download, move or rename, and file deletion. It uses opaque file and folder
IDs, not paths. File account access applies to both the owner and the agent:
read-only accounts cannot upload or move; only full access
allows deletion.

The web server takes an optional `Deps.OwnerFiles` (`web.OwnerFiles`) interface:

- `Browse(ctx, instanceID, folderID, cursor, limit) (OwnerFilePage, error)`
- `Upload(ctx, instanceID, parentID, name, data) (OwnerFile, error)`
- `Download(ctx, instanceID, fileID) (OwnerDownload, error)`

Browse pages contain at most the requested 1–100 entries and an
optional opaque `NextCursor`. Owner file entries have `ID`, `Name`, `Kind`
(`file` or `folder`), optional `Size`, and `MutationAvailable`
(`mutation_available`). The backend sets that flag only for a file whose opaque
ID is bound to a usable version; false or absent hides move and delete and
explains why, without hiding download. It is not an access grant or a guarantee
that a particular mutation is supported. Downloads contain a `Name` and complete
`Data` snapshot. IDs must be opaque URL-safe strings, never private locators.

The corresponding authenticated endpoints are `GET
/api/owner-files/{id}/browse`, `POST /api/owner-files/{id}/upload` (raw binary),
`GET /api/owner-files/{id}/download/{file}`.
Errors do not expose backend details.
Uploads and downloads are limited to 50 MiB and two concurrent transfers; the
backend must also enforce the download limit before allocation. Downloads are
attachments with no-store, `nosniff` and a restrictive CSP.

The app injects `fileOwnerManager` (WebDAV and SFTP backends), so these
endpoints are live; they return 501 only in builds where `Deps.OwnerFiles` or
`Deps.OwnerFileMutations` is nil.

Optional `Deps.OwnerFileMutations` (`web.OwnerFileMutations`) is separate from
`OwnerFiles`:

- `Move(ctx, instanceID, fileID, destinationFolderID, name) error`
- `Delete(ctx, instanceID, fileID) error`

`POST /api/owner-files/{id}/move/{file}` accepts
`{"destination_folder_id":"opaque-id","name":"new-name"}`. An empty
destination selects the account root; an empty or omitted name preserves the
original name. The destination field is required. `POST
/api/owner-files/{id}/delete/{file}` requires `{"confirm":true}`. Both return
204 on completion, 501 when the optional backend or operation is unavailable,
and sanitized errors otherwise. Only files are supported.

The mutation backend must bind every source ID to the file version at issuance
and refuse stale or unversioned IDs, not delete or move changed content.
It must check the destination ID belongs to the same account, never overwrite,
invalidate stale references, and recheck account state, shared access and
endpoint grants at execution and commit. The backend must enforce its own
confinement and operation limits. An uncertain outcome must return
`ErrOwnerUncertain`; clients should check before retrying. These obligations
require app/backend wiring; the web interface does not implement storage or
guarantee those properties.

Settings > File accounts (the `files` adapter page) is a collection table
whose rows open the account's own page (`#/settings/file-accounts/new` to add,
`#/settings/file-accounts/<id>` to edit): choose a type, fill that plugin's
settings, **Test connection**, then Save. The edit page also carries the
account's status, its Enabled switch and Remove. `Deps.FileConnector`
(`web.FileConnector`) has
`Test`, `Connect` and `ForgetIdentity`. `POST
/api/file-accounts/test-connection` tests unsaved settings; when an SFTP
server has no saved fingerprint it replies 409 `identity_required` with the
host, port and fingerprint, and the owner confirms it by retrying with
`confirm_identity`. Create tests, saves, then connects, and rolls the account
back if connecting fails. There is no endpoint review, approval or revoke.
Browser requests cannot set the SFTP host-key pin directly.

File-account status is supplied by the optional `Deps.FileAccountStatus`:
`Check(context.Context, instanceID) error` performs a bounded, non-mutating
check, and `Tools(context.Context, instanceID) ([]string, error)` returns the
currently authorized worker tool names. Implementations must recheck account
access and endpoint approval, enforce their own limits, and not return file
contents. The host records safe check results while holding the same
authorization lease as the check; the web handler never writes health after
the callback returns. Tools are `null` when their status cannot be determined,
not an empty list. A disabled or unapproved account has no tools. The list is a
point-in-time view, not an authorization for later calls; the backend rechecks
those.

The authenticated, CSRF-protected `POST /api/file-accounts/{id}/test` returns
200 after a successful check, 409 when the account is off, needs approval or
the check was superseded, 409 for a changed server key, 501 when the check is unavailable, or a sanitized
error on failure. A superseded check can be retried. Only
safe generic health results are stored. Health describes the last completed
check, not current connectivity; it is unchecked when status is unavailable
or a relevant account setting or grant changes. A check tests basic access,
not every operation; the backend may only check storage availability when no
account root exists yet. The check does not create, edit, move or delete files.

When `FileEndpointReview.NonAtomicMutations` is true, the
account card and review dialog warn that another device can change a file
between Falco's check and an edit, move or delete, potentially overwriting or
removing newer changes. Approval requires a separate explicit
`FileEndpointDecision.AcceptNonAtomicMutations` acknowledgement. The backend
must bind this risk requirement to the review, persist and enforce the
acknowledgement with the grant, and require reapproval when it changes. The
web checks and warning do not prevent concurrent changes.

The host backend must bind each unexpired review ID to the complete current
target and policy, invalidate it on changes, atomically recheck it at approval,
and enforce the resulting grant, including address checks, on every connection.
Changing the host, port, root, server root, peer identity or relevant policy requires a new
approval. Reviews must not connect to unapproved targets or reveal local paths
or credentials. Without an injected callback the endpoints return 501; the
interface alone does not establish or enforce an endpoint grant.

## API (all under `/api`, JSON)

- Workspaces: `GET|POST workspaces`, `GET|PUT|DELETE workspaces/{id}`,
  `GET workspaces/{id}/library-context`,
  `PUT workspaces/{id}/library-context/{fileID}` (`{"mode":"reference"}` or
  `{"mode":"full_text"}`; full text is refused for media files — images and
  audio have no text — with a 400 naming the reason), `PUT conversations/{id}/workspace`
  (`{"workspace_id": id|null}`). Chat list
  rows carry `workspace_id`; `POST conversations` takes an optional
  `workspace_id`. Workspace rows carry `system` (owned by Falco: the Back
  Office — it refuses renames, edits, deletion and chats moved into or out of
  it by hand, 403; a user message in one of its chats is the only way out)
  and `hidden`. Bulk, all or nothing, at most 200 distinct chat ids per
  request: `POST conversations/bulk/move` (`{"ids": [...], "workspace_id":
  id|null}`; a batch naming a Back Office chat is refused whole, 403) and
  `POST conversations/bulk/delete` (`{"ids": [...]}`; running
  replies are stopped first, 409 if a chat stays busy, 404 if any id is
  unknown, and then nothing is deleted). See [workspaces](workspaces.md).
- Back Office visibility: `GET|PUT settings/back-office` (`{"show": bool}`,
  default shown) hides or shows the system-owned Back Office workspace in the
  chat list. Hiding changes only the listing; the workspace and its chats keep
  running. A user message sent to a Back Office chat (`POST
  conversations/{id}/messages`, and resend via `…/rewind`) promotes the chat
  to the global list in the same transaction as the queued reply. The chat list
  limits ordinary and Back Office chats separately. It shows event-only working chats inside the
  Back Office workspace and hides them everywhere else; chats of a hidden
  workspace are not listed at all.
- The chat stream sends a `title` event when opened and when the display title
  changes, even for chats absent from the sidebar.
- Chat provenance: `GET conversations/{id}/messages` returns `provenance`.
  `source: "back_office"` identifies an automated message; `origin_chat_id`
  is omitted if the working chat no longer exists.
- Agent thinking: `GET|PUT settings/thoughts` (`{"show": bool}`, default off)
  and `DELETE settings/thoughts` (removes every stored thought). While `show`
  is off the message list carries no `thoughts` and the stream sends no
  `thoughts` events; when on, call and answer messages carry a `thoughts`
  text, shown as a collapsed "Thinking" note, and reasoning tokens stream
  live as `thoughts` SSE events during the run. See
  [orchestrator](orchestrator.md#agent-thoughts).
- Auth: `auth/setup`, `auth/login`, `auth/logout`, `auth/session`, `auth/state`.
- Version: `GET version` returns `{"version": ...}`, the release version
  stamped into the binary at build time (`dev` for development builds);
  Settings > Advanced shows it in the Restart card.
- Model info: `GET model-info?model=` (context size and price per million
  tokens, matched by name from the reference model list, plus `features` — tools,
  structured output, reasoning, images — when the list states them, and
  `outputs` (text, image, audio) the model makes; `models` presets carry it as
  `model_outputs`; absent
  means unknown, not unsupported, and the pre-save test stays the real check) and
  `GET conversations/{id}/usage` (tokens, context fill and estimated cost of the
  chat model). Prices are estimates. Tokens are the provider's own counts,
  recorded per call in the `model_usage` table (created by the `usage` package,
  outside the main schema version). Background task model calls are not
  attributed to a conversation and are not included.
- Adapter pages: `GET adapters` lists the settings pages that exist now, one for each adapter with an installed plugin, with the adapter's own notices (see [adapters](adapters.md)). Removing the last plugin of a kind removes its page.
- Models: `GET models` (providers, inference `plugins` with settings and `presets`, roles, and `worker_models`: the user's presets; when the agent names no preset, the `worker` role is used), `GET catalog` (the public model list), `GET model-info?model=&provider=` (the provider's own figures win; `from_provider` says so), `POST providers`,
  `PUT|DELETE providers/{id}` (the update also renames the display name; the
  id never changes), `POST providers/{id}/list-models`,
  `POST models/test`, `PUT roles/{orchestrator|worker|guardian}`,
  `PUT|DELETE worker-models/{name}`. Saving a role or worker model first runs a
  text test and a tool-call test; a failing choice is **not** saved (422). A
  failure carries a plain-words `hint`. A worker model may set `mode` to
  `one-shot` (no tools, a single reply; only the text test runs) and add `notes`
  for the agent. The preset form suggests `one-shot` when the reference list shows the
  model without tool support. `structured` (`auto`, `on`, `off`) overrides the
  automatic structured-output choice. Saving an existing name edits the preset
  (on the preset's own page, `#/settings/workers/<name>`). The task view reports `one_shot`, so
  the page hides the tool-call limit and words the retry button for time.
  Plain HTTP and private addresses need explicit approval flags.
- Settings: `settings/runtime`, `instructions` (personality, general instructions, agent name and
  description), `skills`, `skills/{id}`
  (preferences only; core text is not editable).
- Tools (MCP): `mcp` (each server carries a `health` state: `ok`, `error`,
  `unchecked` or `off`, set by the last `discover` and stored in the database), `mcp/servers`, `…/{id}/discover`, `…/{id}/tools/{name}`
  (approve with the version you saw; 409 if it changed). New tools are denied
  until approved. The Exa instance can be toggled and given a key, but cannot be
  deleted or re-addressed.
- Plugins: `GET plugins` (catalog with installed, protected and `enabled` flags, the plain-words `permissions` and the `accounts` of each plugin), `POST plugins/{id}/install`,
  `PUT plugins/{id}/enabled` (`{"enabled": bool}`; switches the whole plugin and reloads the running tools; protected plugins cannot be switched off, 409),
  `DELETE plugins/{id}` (uninstall; protected plugins return 409).
  Settings > Plugins is a table (Plugin, Type, State, Status, Actions) with a search box and state and type filters, and an **Add plugin** action in the page head. A row opens the plugin's own page at `#/settings/plugins/<id>` (settings.js passes the third address part to the tab's `detail`), for installed and available plugins alike: facts, what it may use, its accounts as a flush table whose rows open the account on the adapter's page (found by the plugin's `adapter`), a settings reference when the plugin documents its settings, the Enabled switch (confirmed both ways) and Uninstall or Delete — or Install for a plugin that is not installed. Per-account settings stay on the adapter's page. A third-party zip is reviewed on its own page at `#/settings/plugins/upload` (facts, permissions, findings, Install or Cancel); leaving the page without deciding discards the staged upload.
- Calendars: `calendars` (accounts, installed calendar `plugins` with their settings schema, `access_levels`, `default_access`), `POST calendars`
  (`plugin_id`, `settings` map, `access`, `approve`),
  `PUT/DELETE calendars/{id}`, `calendars/{id}/test` (the result is stored with its time). Secret settings are write-only (`settings` on update changes only the values sent);
  changing `access` resyncs tools at once. Each calendar has `invitations` (switch, mail account, refresh interval, last probe and refresh, a warning when nothing can send, held actions); `GET calendars` also lists `mail_accounts`, `PUT` takes `invite_enabled`, `mail_instance_id`, `refresh_seconds`, `server_mode` (`auto`, `yes`, `no`), and `DELETE calendars/{id}/actions/{action}` discards a held action. Invitation action `detail`, `args` and `summary`, and the calendar's `refresh_error` and `organizer`, are redacted like timer detail before serving. See [calendar](calendar.md).
- File accounts: `GET|POST file-accounts`, `PUT|DELETE file-accounts/{id}`
  save plugin-declared settings and an intended access level. Secrets are
  write-only. `POST file-accounts/{id}/test` performs a non-mutating check
  when the optional host status service is available. The list reports
  currently authorized worker tools or `null` when status is unavailable.
- Channels: `channels` (messaging accounts; same shape and rules as `calendars`, with `PUT/DELETE channels/{id}` and `POST channels/{id}/test` which sends a test message to `{recipient}`),
  contacts: `people` (`GET` returns `{people, groups, identifier_types}`, `POST`, `PUT/DELETE people/{id}`, `POST people/{id}/details`),
  `PUT/DELETE details/{id}` (`status`, `is_approver`, `label`), `contact-changes` (`GET ?status=pending`, `POST …/{id}/approve`, `…/reject`); `/api/status` `review` counts `held`, `quarantined`, `contact_changes`, `library_deletes`, `calendar_invites`, `memory_pending` and `reading_requests` (agent requests waiting for the owner's approval across all kinds; see [library](library.md) and [memory](memory.md)). See [contacts](contacts.md).

  Web reading (a feature plugin, no accounts): `GET /api/reading` (plugin state and grants), `PUT /api/reading` (`{enabled}`), `DELETE /api/reading/grants` (body: the grant as listed), `GET /api/reading-requests`, `POST /api/reading-requests/{id}/decide` (`{decision, scope}`). Pending address requests appear on the Review page. See [reading](reading.md).
  
  `channel-messages` (`GET ?status=held`, `?status=quarantined` for incoming mail the guardian held, `POST …/{id}/release` with `approve_recipients` (for quarantined mail it lets the agent see the message), `POST …/{id}/discard`). `GET` also takes `box=inbox|sent|archive|trash`, the Mailbox page's four server-side filters, and the filing routes `POST …/{id}/archive`, `…/{id}/unarchive`, `…/{id}/trash` (with the Back Office chat cascade for inbound mail), `…/{id}/restore` and `DELETE …/{id}` (hard delete from the Trash only) — see [channels](channels.md). Message `detail` is redacted like timer detail before the listing serves it.
  The Mailbox requests 50 messages per box. **Next** uses the response's
  `next_before_id` as the older page's `before_id`; **Previous** returns to
  the preceding page. Each box keeps its place when switching tabs. Moving
  mail to Trash asks for confirmation when an inbound message has a linked chat
  that might be deleted. **Delete forever** always asks.
  A receive-only account (`receive_only`) is tested without a recipient; its `receive_error` shows the latest fetch problem.
  Block a sender with `PUT details/{id}` and `status: blocked`
  and `timers` (`GET ?pending=1`, `DELETE timers/{id}` cancels,
  `POST timers/{id}/delete` hard-deletes a timer that is not running, with its
  history). Timer rows include
  `local_time` and `time_zone` for schedules created with the local-time
  contract; legacy timers leave both empty. A reminder row also carries its
  text as `reminder`, redacted like `detail`, and omits its raw `args`; plugin
  action rows keep `args` for the reschedule dialog. See [channels](channels.md)
  and [timers](timers.md).
  Scheduled sends include a `scheduled_send` projection with their payload,
  current contact states and effective status. Failure guidance uses fixed
  adapter reason codes, not raw timer or provider errors. Scheduled messages
  in the message-log API also omit provider replies and delivery details.
  Chat Markdown permits internal links only to the Timers and Review routes.
  `POST timers/{id}/replacement-preview`
  validates a complete replacement and returns prepared file metadata;
  `POST timers/{id}/replace` requires `confirmed: true` and the session-bound,
  ten-minute token for the exact prepared preview, then atomically creates
  the reviewed version only while the original is pending and unlinked. Preview
  accepts at most 30 KiB; confirmation allows additional space for prepared
  file metadata and the token, but the timer's 64 KiB argument limit still applies.
  Tokens expire after ten minutes and when the server restarts; preview again
  before confirming.
  Both reject unknown or duplicate JSON fields. The Timers page previews the
  full replacement before confirming it. The Reminders and Scheduled actions
  tabs each keep their own search and status filter when switching tabs or
  refreshing the list. Cancel and replace report conflicts when another
  action has already won.
- Chat: `conversations`, `conversations/{id}/messages`, `…/resolve`,
  `PUT conversations/{id}` (rename, `{title}`), `DELETE conversations/{id}`,
  `…/stop`, `…/rewind` (`{from, content?}`: drop that user message and all
  after it, then resend it, or resend `content` instead; this is retry and
  edit), `…/stream` (SSE: `messages`, `pending`, `status`, `snapshot`, `thoughts`,
  `turn_end`, `error`). The stream is read with `fetch` so the headers can be sent.
  Sending while the agent is busy queues the message (interruption). Worker
  completions wait for the current reply to finish and arrive on the next run.
  `POST conversations/{id}/continue` queues a continuation event after a failed
  or limit-hit run, without sending a user message or moving a Back Office chat.
  It returns 202 on acceptance or 409 if the chat is no longer waiting or
  already has a message queued.
- Notifications: `GET notifications` (newest 200 and `unread`), `POST
  notifications/{id}/read`, `POST notifications/read-all`, `DELETE
  notifications/{id}`, `DELETE notifications`, `POST conversations/{id}/seen`.
  Outside Back Office, triggers in the database write one when a task finishes, fails or hits a
  limit, and when the agent finishes a reply — but a run that ended with the
  quiet NO_REPLY sentinel said nothing visible, so it rings no bell (a run
  that failed or needs review still does); the app writes one directly when
  the agent's `message_user` tool opens a chat, since no run ends there. The
  chat list has a `display`
  state (`working`, `background`, `needs_you`, `attention`, `idle`), is ordered
  by latest activity, and `conversations/{id}/usage` is the whole chat's cost
  with the agent's own context. `workers/{id}/usage` is one worker's.
- Usage tab: `GET usage` gives the agent's and each worker's calls, tokens,
  tool calls and estimated cost (`cost_usd` is null when no model had a known
  price), plus `total_cost_usd`. Workers are the newest 100 that used anything;
  `workers_total` says how many there are and the total covers only those shown.
  Each worker's goal is redacted like other worker text. The tab shows a
  four-fact overview, then the agent's and workers' tables; a worker row opens
  that worker's task page at `#/tasks/<id>`.
- Refs: `GET refs/{type}/{id}` returns a card for a message, file or contact (uniform 404; see `refs.md`).
- Artifacts: `GET artifacts/{id}` (bytes with the stored type, nosniff and a strict
  CSP; 404 if unknown), `GET conversations/{id}/artifacts` (metadata of media made
  by that chat's workers), `POST artifacts/{id}/library` (copy the bytes into the
  Library as the user's file — the chat view's Save to Library control; 200 with
  `duplicate: true` when the bytes already exist); `workers/{id}` adds `artifacts`. A worker preset may
  list `image` and `audio` capabilities when it is one-shot. See [artifacts](artifacts.md).
- Places: `GET places` returns `{places: [...]}`, the bundled "City, Country"
  suggestions for the Agent tab's location box. It works offline; typed text is
  still accepted and validated by the normal location rules.
- Library: `library` (GET list with usage, POST raw file body with `name` and `workspace` in the query), `library/search`, `library/{id}` (PUT tags: `workspaces`, `global` or `remove_workspace` with `when_last`; DELETE), `library/{id}/content` (download or preview), `library/{id}/reindex`; see [library](library.md).
- To-dos: `GET|POST todos/groups`, `GET|PUT|DELETE todos/groups/{id}`, `POST todos/groups/{id}/archive|restore|move`, `GET|POST todos/groups/{id}/tasks`, `GET|PUT|DELETE todos/tasks/{id}`, `POST todos/tasks/{id}/archive|restore|move` (400 invalid, 404 unknown id, 409 stale version or cap conflict, 413 too large; DELETE answers 204 and removes the row for good, a group taking its tasks with it; due times take `due_at` or `due_local`+`due_zone`+`fold`); the `#/todos` page is in `todos.js`; see [to-dos](todos.md). Workspace deletion keeps Library files.
- Attachments: `attachments/{id}` previews model images; `attachments/{id}/content` downloads retained originals or previews a PDF with `?view=1`; `POST attachments/{id}/library` copies a retained original into the Library as the user's file (the chat view's Save to Library control; 409 when no original is retained, 200 with `duplicate: true` when the bytes already exist). Historical originals may be unavailable; see [attachments](attachments.md).
- Tasks: `workers/{id}/resume` (continue a limit-hit or interrupted task), `workers` (newest first, at most 50; each row has `number`, `chat_id`,
  `chat_title`, `status`, `created_at` and `brief`, the first 140 characters of the goal with secrets removed; `q` searches the goal and chat name, or a task number such as `#12`, up to 100 characters; `status` is `active`, `done` or `problem`; bad input is a 400), `workers/{id}`
  (adds `instructions` and the same chat fields), `…/logs`, `…/stop`,
  `…/guidance`, `results/search`, `results/{id}`, `…/chunks`, `status`
  (includes `active_tasks` and `active_by_chat`: queued or running tasks).

- Updates: `GET /api/updates` lists every instance (any adapter) whose pinned
  version is older than the newest one, with what the update adds; `GET /api/plugins`
  adds `outdated` (count of such instances) and `origin` (where the plugin
  came from: `bundled`, `registry` or `user`, shown as the Source fact on
  the plugin page). Settings shows a top notice, an
  **Update available** pill and an **Update** button from these. A failed check
  shows an inline notice with Retry instead of looking current, and an update
  that grants new access focuses Cancel, not Update.
- OAuth broker: `GET /api/instances/{id}/oauth/url` builds the provider consent
  URL for an instance whose plugin declares an `oauth` block (400 when it does
  not); its redirect URI is this server's own origin plus the fixed path
  `/oauth/callback`, which the response also returns so the card can show the
  address to register with the provider. `GET /oauth/callback` is the public
  route the provider redirects the browser to: it verifies the state nonce,
  exchanges the code server-side and stores the refresh token encrypted, then
  shows a small result page. Account payloads carry
  `oauth: {available, connected, redirect_uri}` and plugin payloads carry
  `oauth: true`, which the account card's Connect controls use. See
  [plugin metadata](plugin-metadata.md#oauth-broker).
- Voice: `GET /api/voice` (plugins, sources, download state, saved choices
  including the voice mode switch), `PUT /api/voice` (choices, source overrides
  and the switch), `POST voice/plugins/{id}/download`
  (body `approved_hosts`; queues the model, 409 when the queue is full),
  `POST voice/plugins/{id}/cancel` (queued or running), `DELETE voice/plugins/{id}/files`. Chat messages accept
  `voice: true`. Public read-only routes `/voice/host|lib|module|model/…` feed the
  sandboxed voice frame. The microphone button shows only while the saved
  `enabled` choice is on; read-aloud does not depend on it. See [voice](voice.md).

## Wiring (`internal/app`)

Storage, secrets, plugin store (bundled OpenAI-compatible plugin, Exa seed),
live redactor (via `runner.WithRedactorSource`), inference resolver, worker
runner, gateway, orchestrator loop, scheduler and waker, then the web server.
Skills: workers get the owning plugin's skill (`mcp`, `caldav`) attached to each approved tool.
Preferences edited in the UI reach the next model call. Context pruning reads
the percentages from runtime settings and the window from the model options or
cached catalog (default 8,192 tokens). Each worker is pruned against its own
model's context window, resolved at execution time; the global minimum across
agent-mode models is only a fallback when a worker's model cannot be resolved.
Saving a role, worker model, provider, setting, skill or tool calls
`Reload` before the reply, so these apply live: orchestrator limits and pruning
(the loop is swapped; a running turn finishes on the old one), worker pruning,
worker limits and concurrency. On start, workers left running are marked interrupted and pending conversations
are woken.

## The page

Plain scripts in `internal/web/static`, loaded in the order declared in
`index.html`: the component kit (`ui.js`, `ui-components.js`, `ui-records.js`,
`ui-listbox.js`, `ui-format.js`, `ui-dialogs.js`, `ui-markdown.js`), media,
card and ref helpers, the chat files, the voice frame scripts, one file per
Settings tab, then `settings.js` (the tab shell), `tasks.js`, `pages.js`,
`notes.js`, `library.js`, `todos.js` and `app.js` (login, shell, routing).
`pagerBar` in `ui-components.js` is the shared Previous/Next bar. Lists never
grow in place: the Tasks list pages by offset (`GET workers` returns `workers`,
`more` and `total`), and the activity and call logs page by cursor
(`next_after`), keeping the cursors already seen so Previous works. Styles are in
`app.css` (tokens first; toasts, notices and the feedback rules are described
in the design language); the rules they follow are in
[design-language](design-language.md). Dialogs keep their head fixed and scroll their content, so a long form never pushes the foot buttons out of reach. A message waiting for approval (a send to someone not yet approved) opens an **Approval needed** dialog over whatever page is showing, with **Approve and send**, **Discard** and **Decide later**. The same dialog carries edits and deletes of contacts and deletes of Library files that the agent asked for. The app checks `review` in `GET status` every few seconds and, when a message is held, fetches `GET channel-messages?status=held` (plus the pending contact changes and Library deletions) and offers each request once; it never stacks on another open dialog. Anything not decided stays on the Review page, and the Review link in the sidebar shows a count of waiting messages. Below the waiting list the Review page shows a **Decided** section: the immutable receipts of past approval decisions, newest first, from `GET /api/approval-receipts` (receipt `summary` and `note` are redacted like timer detail before serving; see [approvals](approvals.md)). Everything is built with `textContent`; Markdown is rendered
by our own small renderer that never produces raw HTML. It is used for both
your messages and the agent's. Tool requests, results, worker logs and task
results that are valid JSON are shown indented. Markdown supports tables.

The shell has a sidebar (chat list, then the destinations in collapsible Work,
Knowledge and System groups — Log out is the last row of System), a top bar and
the main area. The sidebar collapses on wide screens and is a drawer on narrow
ones. Each chat has its own address (`#/chat/<id>`). Screens: Chat (stop,
retry from any message, edit and resend, rename, delete), Tasks, and Settings.
Settings opens as a full-screen two-pane workspace: the chat sidebar hides
while it is open (the saved sidebar state is untouched), a 240 px navigation
rail with a back link holds the vertical tabs (Agent, Models, Workers, Tools,
Calendars, Channels, Plugins, Skills, Advanced) and the content stage beside it
is up to 920 px wide; below 860 px the rail becomes a horizontal tab strip and
the back link moves into the top bar. Channels shows one section per channel plugin, each with its own add button that opens the add page (`#/settings/channels/new`, optionally `?plugin=<id>`). Review, Mailbox, Contacts, Library and Timers are core pages with their own sidebar entries beside Tasks and Settings (the Library page is described in [library](library.md), the Mailbox in [channels](channels.md)); they work across all plugins. Adding an account whose plugin has a pair (such as SMTP and IMAP for email) continues straight into a second step on the same page, with the shared login filled in and a Skip for now way out; a receive-only account is checked as soon as it is added. When an enabled account can receive messages and no guardian model is set, the Channels tab offers **Use the chat model** or **Choose another** in place. The account's own page edits its name, access level and saved settings (server, port, security, secrets) inline through `PUT channels/{id}` or `PUT calendars/{id}` — an omitted secret keeps its stored value and an emptied optional field is removed — with the sign-in, invitation and tools & data controls in their own cards beside it. A receive-only account is checked with `POST channels/{id}/test` and no body; a failed test includes the plugin's short reason. `GET skills` returns each skill's plugin `name`.

Everyday content comes first and technical data sits one click away.
`subTabs` in `ui-components.js` builds the tab strip a task detail page uses.
Settings pages with raw data (Models, Workers, Tools, Skills and the adapter
pages) instead offer a quiet **Technical** toggle button in the page head that
swaps the tab's content for its raw JSON (never API keys). A task
opens at `#/tasks/<id>` with **Overview** (brief, result, add context, stop),
**Activity** (plain-language steps) and **Technical** (IDs, limits, events, raw
log). Every collection page follows the same standard (design language:
"Lists and details pages"): one encapsulated toolbar with the page's single
search, one neat table, and a details page per record — `#/tasks/<id>`,
`#/timers/<id>` (and `.../<id>/edit`), `#/memory/<id>` (and `.../new`, `.../<id>/edit`), `#/todos/<group>/<task>` (and `.../new`),
`#/settings/workers/<name>`, `#/settings/tools/<id>`,
`#/settings/<adapter>/<account>` and `#/settings/file-accounts/<id>`. The Timers
page splits its list into two tabs — **Reminders** and **Scheduled actions** —
each with its own encapsulated toolbar and one table under the shared `subTabs`
strip. Row
actions follow one order: common safe actions in the row, everything else in
the row's `...` menu, safest first, Delete last and confirmed. A task page
that refreshes itself keeps the reader's open tab and
keyboard focus across redraws (`subTabs` takes `initial` and `onPick`), and a
failed status check shows an inline notice with Retry instead of freezing.
Tool steps in chat use short friendly phrases (`toolLabel`); the raw
request and result are inside "Technical details". Every few seconds the page
checks `status`: a pulsing badge in the top bar and on the Tasks link shows
running tasks, and a chat shows a note while only workers are still busy.

Chat titles: after the first message of an untitled chat, the chat model is
asked once for a 2 to 6 word title. It is redacted and used only if the title
is still empty. A title you set is never replaced, and on any failure the chat
keeps the start of its first visible message as its name — a user message or
an assistant reply (a chat the agent opened with its `message_user` tool has
only the latter), never a tool call's arguments or the quiet NO_REPLY
sentinel.

How the chat stays steady during long tool runs: events only update state, and
one redraw runs per animation frame. Each message, and each run of tool calls,
has a stable key and signature (`blockSig`) and is drawn once; a group of tool steps updates in place and
builds a step's details only when opened. A tool result is paired with the
earliest call still waiting for one. Text the model writes before a tool call
is stored as its own assistant message, so it stays visible. The live text of a
reply stays on screen until its stored message arrives. The "Latest" jump
button sits anchored inside `.dock`, so it stays above tall composers and
notices.

Accessibility: landmarks, skip link, labelled fields, ARIA tabs, listboxes and
switches with keyboard use, live regions for replies and errors, visible focus,
reduced-motion support and contrast checked for light and dark themes.

## Limitations

- One administrator.
- Saving settings applies them without a restart: tool approvals and changes,
  the loop threshold, the result chunk size, pruning and the run limits.
- Worker skills are one derived copy (`mcp:<tool alias>`) of the plugin skill
  per bound tool, hidden from the skills view; edit the original (`mcp`).
- The orchestrator summarises old turns with a model-free extract and keeps
  summaries in memory: it prunes inside a database transaction, where a model
  call would deadlock the single database connection. Workers use the model
  summariser and a stored summary.
- Stop cancels the running turn. If it lands in the middle of a tool call the
  chat may be marked "needs review" and must be marked reviewed before it
  continues. Deleting or rewinding such a chat needs that review first.
- Tool listings reach models as prompt text because the codec has no dynamic
  tool list.
- Worker-model capability tests cover text and tool calls only.

## Tests

`go test -race ./internal/app` starts the real server with a fake
OpenAI-compatible provider and checks setup, model tests, chat with a worker,
redaction, Exa rules, restart, and the auth/CSRF/origin/host/size denial paths.

`internal/app/acceptance_test.go` scripts the first-slice scenarios that need no
browser or live model: first-admin setup race, chat while a worker runs,
guidance and stop, restart leaving no worker running, skill loading with
preferences, context pruning under a long conversation, containment of private
addresses and the fixed Exa URL, and SSE streams (session needed, secrets
absent, at most 8 open). Not automated: accessibility in a browser, real-model
quality and the live Exa service. Package tests cover plugin hardening, install
parsing, result chunking, limits and crash handling.

The browser-script tests in `internal/web/jstest` run through
`go test ./internal/web`. Those that draw pages need jsdom and skip (with a
log line) when it is missing. To run them for real, install jsdom somewhere
(`npm i jsdom`) and run `FALCO_JSDOM=<that folder> go test ./internal/web`;
with the variable set, a skipped test fails.

## Billing refusals during the capability test

If the provider refuses the test for spending or credit reasons (for example a key limit too low for a model that charges per search), the model is not judged. The reply sets `can_save_anyway` when the tool check passed, and the worker preset page offers "Save without this check" (`force: true`). Other failures can never be forced.

## Skipping the model test

A worker preset can be saved without the capability check (`skip_test: true`; the dialog's "Test the model before saving" box). Use it for slow models, such as deep research, that cannot answer a quick check within the test timeout.

## Attachments

The composer has a paperclip and accepts dropped files. Files upload one at a time and show as chips; see [attachments](attachments.md) for the endpoints and limits. The paperclip is hidden in voice mode.

On every settings page the top bar says just "Settings"; the tab's own title is the page heading (the only `h1`), and the window title reads "<Tab> · Settings · Falco".
