# Web server and application (`internal/web`, `internal/app`, `cmd/falco`)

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
| `-listen` | Address (default `127.0.0.1:8484`). |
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
- Responses carry a strict CSP (`default-src 'self'`, no inline script or
  style), `nosniff`, `no-referrer`, frame denial and `no-store` for API data.
- Text from the API (model output, tool output, worker logs) is passed through
  the live redactor and is shown with `textContent` only. Tool and worker text is
  marked untrusted in the UI.
- Provider and Exa keys are write-only: the API reports only whether one is set.

## API (all under `/api`, JSON)

- Auth: `auth/setup`, `auth/login`, `auth/logout`, `auth/session`, `auth/state`.
- Models: `GET models`, `GET catalog` (OpenRouter), `POST providers`,
  `PUT|DELETE providers/{id}`, `POST providers/{id}/list-models`,
  `POST models/test`, `PUT roles/{orchestrator|worker}`,
  `PUT|DELETE worker-models/{name}`. Saving a role or worker model first runs a
  text test and a tool-call test; a failing choice is **not** saved (422).
  Plain HTTP and private addresses need explicit approval flags.
- Settings: `settings/runtime`, `instructions`, `skills`, `skills/{id}`
  (preferences only; core text is not editable).
- Tools (MCP): `mcp`, `mcp/servers`, `…/{id}/discover`, `…/{id}/tools/{name}`
  (approve with the version you saw; 409 if it changed). New tools are denied
  until approved. The Exa instance can be toggled and given a key, but cannot be
  deleted or re-addressed.
- Chat: `conversations`, `conversations/{id}/messages`, `…/resolve`,
  `…/stream` (SSE: `messages`, `pending`, `status`, `snapshot`, `turn_end`,
  `error`). The stream is read with `fetch` so the headers can be sent.
  Sending while the agent is busy queues the message (interruption).
- Tasks: `workers`, `workers/{id}`, `…/logs`, `…/stop`, `…/guidance`,
  `results/search`, `results/{id}`, `…/chunks`, `status`.

## Wiring (`internal/app`)

Storage, secrets, plugin store (bundled OpenAI-compatible plugin, Exa seed),
live redactor (via `runner.WithRedactorSource`), inference resolver, worker
runner, gateway, orchestrator loop, scheduler and waker, then the web server.
On start, workers left running are marked interrupted and pending conversations
are woken.

## Accessibility

Semantic landmarks, a skip link, labelled fields, focus moved to the heading
on view change, `aria-live` regions for streamed replies and errors, full
keyboard use (Ctrl+Enter sends), visible focus and high-contrast colours.

## Limitations

- One administrator.
- Skills are stored and editable but are not yet attached to worker runs or the
  orchestrator in this wiring; context summaries are not wired either.
- Some runtime limits (loop config, chunk size, prune percentages) apply after a
  restart; worker limits and concurrency apply live.
- A running orchestrator turn cannot be cancelled; interruption queues a new
  message that is handled next.
- Tool listings reach models as prompt text because the codec has no dynamic
  tool list.
- Worker-model capability tests cover text and tool calls only.

## Tests

`go test -race ./internal/app` starts the real server with a fake
OpenAI-compatible provider and checks setup, model tests, chat with a worker,
redaction, Exa rules, restart, and the auth/CSRF/origin/host/size denial paths.
