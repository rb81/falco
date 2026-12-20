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
| `-origin` | Public origin, e.g. `https://falco.example`. Required when not on loopback. |
| `-tls-cert`, `-tls-key` | TLS files. Required when not on loopback. |

On first visit the page asks for an administrator password (15 characters or
more). Setup works once; later visits show the login form.
Stop with Ctrl+C: new requests stop, running work gets a short grace period.

## Security model

- Loopback by default. A non-loopback address is refused without TLS and an
  explicit origin.
- Every `/api/*` endpoint except setup, login and the session check needs a
  valid session cookie. Changing requests also need the `X-Falco-CSRF` header,
  the marker header `X-Falco-Request: 1`, a matching `Origin`, and a
  `Sec-Fetch-Site` that is not cross-site. The `Host` header must match the
  configured origin.
- JSON bodies must be `application/json`, have no unknown fields, and stay
  under the size limit (413 otherwise).
- Responses carry a strict CSP (`default-src 'none'`, scripts, styles, images
  and connections from this origin only; no inline script or style), `nosniff`, `no-referrer`, frame denial and `no-store` for API data.
- Text from the API (model output, tool output, worker logs) is passed through
  the live redactor and is shown with `textContent` only. Tool and worker text is
  marked untrusted in the UI.
- Provider and Exa keys are write-only: the API reports only whether one is set.

## API (all under `/api`, JSON)

- Workspaces: `GET|POST workspaces`, `GET|PUT|DELETE workspaces/{id}`,
  `GET workspaces/{id}/library-context`,
  `PUT workspaces/{id}/library-context/{fileID}` (`{"mode":"reference"}` or
  `{"mode":"full_text"}`), `PUT conversations/{id}/workspace`
  (`{"workspace_id": id|null}`). Chat list
  rows carry `workspace_id`; `POST conversations` takes an optional
  `workspace_id`. Bulk, all or nothing, at most 200 distinct chat ids per
  request: `POST conversations/bulk/move` (`{"ids": [...], "workspace_id":
  id|null}`) and `POST conversations/bulk/delete` (`{"ids": [...]}`; running
  replies are stopped first, 409 if a chat stays busy, 404 if any id is
  unknown, and then nothing is deleted). See [workspaces](workspaces.md).
- Agent thinking: `GET|PUT settings/thoughts` (`{"show": bool}`, default off)
  and `DELETE settings/thoughts` (removes every stored thought). While `show`
  is off the message list carries no `thoughts`; when on, call and answer
  messages carry a `thoughts` text, shown as a collapsed "Thinking" note. See
  [orchestrator](orchestrator.md#agent-thoughts).
- Auth: `auth/setup`, `auth/login`, `auth/logout`, `auth/session`, `auth/state`.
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
- Models: `GET models` (providers, inference `plugins` with settings and `presets`, roles, and `worker_models`: the user's presets plus the built-in `general` worker, marked `built_in`, which the Workers tab shows read-only as a card; the first card is the default), `GET catalog` (the public model list), `GET model-info?model=&provider=` (the provider's own figures win; `from_provider` says so), `POST providers`,
  `PUT|DELETE providers/{id}`, `POST providers/{id}/list-models`,
  `POST models/test`, `PUT roles/{orchestrator|worker|guardian}`,
  `PUT|DELETE worker-models/{name}`. Saving a role or worker model first runs a
  text test and a tool-call test; a failing choice is **not** saved (422). A
  failure carries a plain-words `hint`. A worker model may set `mode` to
  `one-shot` (no tools, a single reply; only the text test runs) and add `notes`
  for the agent. The preset form suggests `one-shot` when the reference list shows the
  model without tool support. `structured` (`auto`, `on`, `off`) overrides the
  automatic structured-output choice. Saving an existing name edits the preset
  (the settings page has an Edit button). The task view reports `one_shot`, so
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
- Plugins: `GET plugins` (catalog with installed and protected flags), `POST plugins/{id}/install`,
  `DELETE plugins/{id}` (uninstall; protected plugins return 409).
- Calendars: `calendars` (accounts, installed calendar `plugins` with their settings schema, `access_levels`, `default_access`), `POST calendars`
  (`plugin_id`, `settings` map, `access`, `approve`),
  `PUT/DELETE calendars/{id}`, `calendars/{id}/test` (the result is stored with its time). Secret settings are write-only (`settings` on update changes only the values sent);
  changing `access` resyncs tools at once. See [calendar](calendar.md).
- Channels: `channels` (messaging accounts; same shape and rules as `calendars`, with `PUT/DELETE channels/{id}` and `POST channels/{id}/test` which sends a test message to `{recipient}`),
  contacts: `people` (`GET` returns `{people, groups, identifier_types}`, `POST`, `PUT/DELETE people/{id}`, `POST people/{id}/details`),
  `PUT/DELETE details/{id}` (`status`, `is_approver`, `label`), `contact-changes` (`GET ?status=pending`, `POST …/{id}/approve`, `…/reject`); `/api/status` `review` counts `contact_changes`. See [contacts](contacts.md).
  
  `channel-messages` (`GET ?status=held`, `?status=quarantined` for incoming mail the guardian held, `POST …/{id}/release` with `approve_recipients` (for quarantined mail it lets the agent see the message), `POST …/{id}/discard`).
  A receive-only account (`receive_only`) is tested without a recipient; its `receive_error` shows the latest fetch problem.
  Block a sender with `PUT details/{id}` and `status: blocked`
  and `timers` (`GET ?pending=1`, `DELETE timers/{id}`). Timer rows include
  `local_time` and `time_zone` for schedules created with the local-time
  contract; legacy timers leave both empty. See [channels](channels.md) and
  [timers](timers.md).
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
  Both reject unknown or duplicate JSON fields. The Timers
  page previews the full replacement before confirming it. Cancel and replace
  report conflicts when another action has already won.
- Chat: `conversations`, `conversations/{id}/messages`, `…/resolve`,
  `PUT conversations/{id}` (rename, `{title}`), `DELETE conversations/{id}`,
  `…/stop`, `…/rewind` (`{from, content?}`: drop that user message and all
  after it, then resend it, or resend `content` instead; this is retry and
  edit), `…/stream` (SSE: `messages`, `pending`, `status`, `snapshot`, `turn_end`,
  `error`). The stream is read with `fetch` so the headers can be sent.
  Sending while the agent is busy queues the message (interruption).
- Notifications: `GET notifications` (newest 200 and `unread`), `POST
  notifications/{id}/read`, `POST notifications/read-all`, `DELETE
  notifications/{id}`, `DELETE notifications`, `POST conversations/{id}/seen`.
  Triggers in the database write one when a task finishes, fails or hits a
  limit, and when the agent finishes a reply. The chat list has a `display`
  state (`working`, `background`, `needs_you`, `attention`, `idle`), is ordered
  by latest activity, and `conversations/{id}/usage` is the whole chat's cost
  with the agent's own context. `workers/{id}/usage` is one worker's.
- Usage tab: `GET usage` gives the agent's and each worker's calls, tokens,
  tool calls and estimated cost (`cost_usd` is null when no model had a known
  price), plus `total_cost_usd`. Workers are the newest 100 that used anything;
  `workers_total` says how many there are and the total covers only those shown.
- Refs: `GET refs/{type}/{id}` returns a card for a message, file or contact (uniform 404; see `refs.md`).
- Artifacts: `GET artifacts/{id}` (bytes with the stored type, nosniff and a strict
  CSP; 404 if unknown), `GET conversations/{id}/artifacts` (metadata of media made
  by that chat's workers); `workers/{id}` adds `artifacts`. A worker preset may
  list `image` and `audio` capabilities when it is one-shot. See [artifacts](artifacts.md).
- Places: `GET places` returns `{places: [...]}`, the bundled "City, Country"
  suggestions for the Agent tab's location box. It works offline; typed text is
  still accepted and validated by the normal location rules.
- Library: `library` (GET list with usage, POST raw file body with `name` and `workspace` in the query), `library/search`, `library/{id}` (PUT tags: `workspaces`, `global` or `remove_workspace` with `when_last`; DELETE), `library/{id}/content` (download or preview), `library/{id}/reindex`; see [library](library.md). Workspace deletion keeps Library files.
- Attachments: `attachments/{id}` previews model images; `attachments/{id}/content` downloads retained originals or previews a PDF with `?view=1`. Historical originals may be unavailable; see [attachments](attachments.md).
- Tasks: `workers/{id}/resume` (continue a limit-hit or interrupted task), `workers` (newest first, at most 50; each row has `number`, `chat_id`,
  `chat_title`, `status`, `created_at` and `brief`, the first 140 characters of the goal with secrets removed; `q` searches the goal and chat name, or a task number such as `#12`, up to 100 characters; `status` is `active`, `done` or `problem`; bad input is a 400), `workers/{id}`
  (adds `instructions` and the same chat fields), `…/logs`, `…/stop`,
  `…/guidance`, `results/search`, `results/{id}`, `…/chunks`, `status`
  (includes `active_tasks` and `active_by_chat`: queued or running tasks).

- Updates: `GET /api/updates` lists every instance (any adapter) whose pinned
  version is older than the newest one, with what the update adds; `GET /api/plugins`
  adds `outdated` (count of such instances). Settings shows a top notice, an
  **Update available** pill and an **Update** button from these.
- Voice: `GET /api/voice` (plugins, sources, download state, saved choices),
  `PUT /api/voice` (choices and source overrides), `POST voice/plugins/{id}/download`
  (body `approved_hosts`; queues the model, 409 when the queue is full),
  `POST voice/plugins/{id}/cancel` (queued or running), `DELETE voice/plugins/{id}/files`. Chat messages accept
  `voice: true`. Public read-only routes `/voice/host|lib|module|model/…` feed the
  sandboxed voice frame. See [voice](voice.md).

## Wiring (`internal/app`)

Storage, secrets, plugin store (bundled OpenAI-compatible plugin, Exa seed),
live redactor (via `runner.WithRedactorSource`), inference resolver, worker
runner, gateway, orchestrator loop, scheduler and waker, then the web server.
Skills: workers get the owning plugin's skill (`mcp`, `caldav`) attached to each approved tool.
Preferences edited in the UI reach the next model call. Context pruning reads
the percentages from runtime settings and the window from the model options or
cached catalog (default 8,192 tokens; workers use the smallest window of their
models). Saving a role, worker model, provider, setting, skill or tool calls
`Reload` before the reply, so these apply live: orchestrator limits and pruning
(the loop is swapped; a running turn finishes on the old one), worker pruning,
worker limits and concurrency. On start, workers left running are marked interrupted and pending conversations
are woken.

## The page

Plain scripts in `internal/web/static`, loaded in this order:
the component kit `ui.js` (element builder, icons, toasts, API client),
`ui-components.js` (cards, rows, tables, fields, switches, status lights, sub-tabs),
`pagerBar` in `ui-components.js` is the shared Previous/Next bar. Lists never grow in place: the Tasks list pages by offset (`GET workers` returns `workers`, `more` and `total`), and the activity and call logs page by cursor (`next_after`), keeping the cursors already seen so Previous works.
`ui-records.js` (`recordCard` and `recordList`: one card per record, with a pager, for records a table row cannot hold),
`ui-listbox.js` (drop-downs and the floating popup helper), `ui-format.js` (token and cost text), `ui-dialogs.js`
and `ui-markdown.js` (the safe renderer); the chat files `workspaces.js` (the workspace groups at the top of the sidebar, alphabetical, and their dialogs), `chat-list.js` (sidebar
list), `chat-steps.js` (small pure helpers) and `chat.js` (the chat screen); one
file per Settings tab, `settings-common.js` (shared helpers), `settings-agent.js`,
`settings-models.js`, `settings-providers.js`, `settings-workers.js`, `settings-tools.js`, `settings-accounts.js` (the generic account list that
every "accounts" page uses), `settings-plugins.js`,
`settings-skills.js` and `settings-advanced.js`, then `settings.js` (the tab
shell: the sidebar is built from the core tabs and `GET adapters`, see [adapters](adapters.md); last because it refers to the tab builders); then `tasks.js`, `pages.js` (the Review, Contacts and Timers pages, and the approval card shared with the chat), `notes.js` (the bell, its panel and the grouped three-second pop-up card; pop-up choices are kept in the browser) and `app.js` (login, shell, routing, the
background-activity badge). Styles
are in `app.css` (tokens first; toasts, notices and the feedback rules are described in the design language); the rules they follow are in [design-language](design-language.md). A message waiting for approval (a send to someone not yet approved) opens an **Approval needed** dialog over whatever page is showing, with **Approve and send**, **Discard** and **Decide later**. The app checks `review` in `GET status` every few seconds and, when a message is held, fetches `GET channel-messages?status=held` and offers each request once; it never stacks on another open dialog. Anything not decided stays on the Review page, and the Review link in the sidebar shows a count of waiting messages. Everything is built with `textContent`; Markdown is rendered
by our own small renderer that never produces raw HTML. It is used for both
your messages and the agent's. Tool requests, results, worker logs and task
results that are valid JSON are shown indented. Markdown supports tables.

The shell has a sidebar (chat list, Tasks, Settings, log out), a top bar and
the main area. The sidebar collapses on wide screens and is a drawer on narrow
ones. Each chat has its own address (`#/chat/<id>`). Screens: Chat (stop,
retry from any message, edit and resend, rename, delete), Tasks, and Settings
with vertical tabs (Agent, Models, Workers, Tools, Calendars, Channels, Plugins, Skills, Advanced). Channels shows one section per channel plugin, each with its own add button. Review, Contacts, Library and Timers are core pages with their own sidebar entries beside Tasks and Settings (the Library page is described in [library](library.md)); they work across all plugins. Adding an account whose plugin has a pair (such as SMTP and IMAP for email) continues straight into a second step with the shared login filled in; a receive-only account is checked as soon as it is added. When an enabled account can receive messages and no guardian model is set, the Channels tab offers **Use the chat model** or **Choose another** in place. Each account card has **Edit settings**, which changes any saved setting (server, port, security, secrets) through `PUT channels/{id}` or `PUT calendars/{id}`; an omitted secret keeps its stored value and an emptied optional field is removed. A receive-only account is checked with `POST channels/{id}/test` and no body; a failed test includes the plugin's short reason. `GET skills` returns each skill's plugin `name`.

Everyday content comes first and technical data sits one click away.
`subTabs` in `ui-components.js` builds the tab strip. Models, Workers, Tools and Skills have a
second **Technical** tab with the page's raw JSON (never API keys). A task
opens at `#/tasks/<id>` with **Overview** (brief, result, add context, stop),
**Activity** (plain-language steps) and **Technical** (IDs, limits, events, raw
log). Tool steps in chat use short friendly phrases (`toolLabel`); the raw
request and result are inside "Technical details". Every few seconds the page
checks `status`: a pulsing badge in the top bar and on the Tasks link shows
running tasks, and a chat shows a note while only workers are still busy.

Chat titles: after the first message of an untitled chat, the chat model is
asked once for a 2 to 6 word title. It is redacted and used only if the title
is still empty. A title you set is never replaced, and on any failure the chat
keeps the start of its first message as its name.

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

If the provider refuses the test for spending or credit reasons (for example a key limit too low for a model that charges per search), the model is not judged. The reply sets `can_save_anyway` when the tool check passed, and the worker preset dialog offers "Save without this check" (`force: true`). Other failures can never be forced.

## Skipping the model test

A worker preset can be saved without the capability check (`skip_test: true`; the dialog's "Test the model before saving" box). Use it for slow models, such as deep research, that cannot answer a quick check within the test timeout.

## Attachments

The composer has a paperclip and accepts dropped files. Files upload one at a time and show as chips; see [attachments](attachments.md) for the endpoints and limits. The paperclip is hidden in voice mode.

On every settings page the top bar says just "Settings"; the tab's own title is the page heading (the only `h1`), and the window title reads "<Tab> · Settings · Falco".
