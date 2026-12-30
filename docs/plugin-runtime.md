# Plugin runtime

`internal/pluginrt` executes single-file JavaScript ES module plugins inside
an embedded QuickJS-ng WebAssembly reactor (`qjs/reactor.wasm`) run by
`wazero`. Each plugin invocation runs in a fresh, isolated WebAssembly linear
memory instance and QuickJS runtime with no shared JavaScript heap between
calls.

## Containment and resource limits

- **No OS capabilities:** The reactor omits `quickjs-libc`, stdio, filesystem,
  process, environment, and raw socket APIs. The `wasi_snapshot_preview1` host
  stubs return `EBADF` for all file-descriptor operations and supply only bounded
  random bytes (`crypto/rand`) and clock readings.
- **No module loading or dynamic eval:** Plugins are compiled as ES modules
  with no module loader (`import` fails) and with `eval`, `Function`, and
  function prototype constructors disabled before plugin code runs.
- **Hard limits per call** (defaults; ceilings in parentheses):

  | Limit | Default | Ceiling |
  | --- | --- | --- |
  | WASM memory (`MemoryPages`) | 256 pages / 16 MiB | 1,024 pages / 64 MiB |
  | QuickJS heap (`JSMemoryBytes`) | 10 MiB | below the WASM cap |
  | Call stack (`JSStackBytes`) | 512 KiB | 4 MiB |
  | Wall-clock (`Timeout`) | 30s | 5m |
  | Helper calls (`MaxHelperCalls`) | 64 | 256 |
  | Return payload (`MaxOutputBytes`) | 2 MiB | 16 MiB |
  | `ctx.emit` events | 4,096 / 64 KiB each / 4 MiB total | — |

  Wall-clock is enforced via context cancellation and interrupt polling.
  Uncatchable limit/timeout errors abort JS execution even if plugin
  code wraps calls in `try/catch`. A call whose limits do not fit its
  engine — a QuickJS heap at or above the WASM cap, or an output limit whose
  reactor slack would not fit — is refused at validation instead of silently
  shrinking a check. Calls that make images or audio run on a second engine
  built by `inference.NewMediaEngine`, which pairs its 64 MiB ceiling with the
  media limits by construction.
- **Bounded error text:** when a call fails, only the first 512 bytes of the
  plugin-supplied message (cut on a UTF-8 boundary) are copied into the Go
  error, so a hostile plugin cannot bloat logs or results with a
  multi-megabyte error string. The error **kind** comes only from errors the
  host itself issued during the call (a denied helper, a limit the host
  enforced): the guest forges any text it likes, including the sentinel
  messages and the engine's own limit texts, so a returned message that
  matches nothing the host issued is always a plain plugin error. Oversized
  results are refused by the host's own length check, not by an error text.

## Helpers and credentials

Plugins only access helpers explicitly granted in `Permissions.Helpers`:

- `http.request(req)` and `http.stream(req, onChunk)`: Dispatched through an
  `HTTPTransport` (defaulting to `httpegress.Client` built from approved
  destinations). Header values of the form `{"secret":"name","prefix":"..."}`
  are resolved in Go only when `Permissions.SecretBindings` binds that secret
  setting, destination, and HTTP header name. For HTTP Basic, use
  `{"secret":"password","basic_user":"name"}`: Go builds
  `Basic base64(name:secret)` itself, so the plugin never sees the password.
  `basic_user` cannot contain `:` or CR/LF/NUL and cannot be combined
  with `prefix` or `suffix`. Redirects are rejected. Bodies cross the boundary
  as text, so a binary reply (an audio file) arrives corrupted; pass
  `b64: true` in the `http.stream` request to receive the chunks as base64
  instead: every chunk except the last encodes whole 3-byte groups, so the
  pieces concatenate into one valid base64 string of the raw bytes.
- `tcp.open({socket})`: opens a TLS-protected text socket the plugin's
  metadata declares by name (see [plugin metadata](plugin-metadata.md)). The
  core fixes host, port and mode (`tls` from the first byte, or `starttls`)
  and dials through the same egress rules as HTTP.
  - **Handle:** `readLine(timeoutMs?)` (up to 16 KiB; with a timeout it returns
    `null` if nothing arrives in time, up to 5 minutes, and keeps any half-read
    line), `read(n, binary?)` (up to 1 MiB; binary returns one character per
    byte so non-UTF-8 text survives), `write(...parts)`, `startTLS()`,
    `close()` and `secure`.
  - **Secret writes:** a write part is a string or `{secret, encode, user}`;
    `encode` is `raw`, `quoted`, `b64` or `plain_b64` (SASL PLAIN, with
    `user`). Secrets must be listed in `socket_secrets`, are encoded by the
    core and are refused until TLS is active. `startTLS()` fails if unread
    plain-text data is buffered.
  - **Attachment writes:** an adapter can bind approved attachment bytes to a
    single call. `write({attachment: token, offset, length})` writes that slice
    as MIME base64 lines, only after TLS. Tokens cannot access files, paths,
    other calls or plugin state. Offsets must be multiples of 57; slices are at
    most 58,368 bytes and non-final slices must also be multiples of 57.
    Encoding stays in Go, outside the JavaScript heap.
  - **Limits:** 2 open sockets, 1,024 operations, 16 MiB read and 64 MiB
    written per call; plain text and unlisted sockets are never allowed.
    Read bytes count when they arrive, so a half-read line a timed-out read
    saved is already charged, and writes count cumulatively, not just per
    call. Existing per-write and socket-operation ceilings still apply to
    attachments; no runtime limits are raised for them.
- `log.info/warn/error(msg, fields)`: Scrubbed through `redact.Redactor`
  before reaching `Logger`; failed redaction fails closed without forwarding
  original text, and a logger with no redactor at all gets a
  `[REDACTION_FAILED]` marker instead of raw plugin text.
- `crypto.sha256(data)`, `crypto.hmacSha256(key, data)`, and
  `crypto.randomBytes(n)`: Accept UTF-8 strings or `Uint8Array` and return
  `Uint8Array` (max 1 MiB input, max 4,096 random bytes).
- `time.now()`: Returns UTC Unix milliseconds.
- `ctx.deadline`, `ctx.cancelled()`, `ctx.emit(event)`, and `ctx.state`:
  Per-instance state (`MemoryStateStore`) is bounded to 64 keys, 16 KiB per
  value, and 64 KiB total in memory (lost on restart).
- `ctx.records.put(collection, id, fields)`, `.get`, `.delete` and
  `.list(collection, {after, limit})`: persistent records, only for plugins
  that declare `records:` (otherwise the helper is denied). See
  [plugin-records.md](plugin-records.md).
- `ctx.files.execute()`: present only when a files adapter binds a
  call-scoped capability. It accepts no arguments, runs at most once and
  returns only an acknowledgement. The backend result remains in Go for
  adapter validation and is never returned to JavaScript. The app binds it
  only for approved files tools.

## Request correlation IDs

`RequestRegistry` allocates a cryptographically random 128-bit hex ID per call,
bound to `(pluginID, instanceID, operation, expiresAt)`. Unknown, expired,
reused, or mismatched completions return `ErrRequestID`. The plugin store owns
one registry and attaches it to every call `RuntimeConfig` builds, so all
adapters correlate in the same registry; the engine's per-call default exists
only for direct engine users such as tests.

## Limits and residual risks

This package is the isolated execution foundation only. It does not parse YAML
front matter (see [plugin metadata](plugin-metadata.md)), store plugins or
encrypted secrets in SQLite, implement domain adapters, or authorize UI user
actions. WASM containment limits what a plugin can do, but the user still
decides which third-party plugins to install: see
[plugin packages](plugin-packages.md) for the review they approve first.

The JavaScript engine's memory counter (in `qjs/quickjs.c`) can drift on
wasm32 because the size the allocator reports for a live block can change. It
now stops at zero instead of aborting, so a long-running plugin is no longer
killed with a false "memory limit exceeded". The hard memory limit is still
enforced by the WASM runtime. Regression test: `TestLongStringGrowth`.
