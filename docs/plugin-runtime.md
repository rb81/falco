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
- **Hard limits per call:** Linear WASM memory is capped by `MemoryPages`
  (default 256 pages / 16 MiB, ceiling 1,024 pages / 64 MiB), QuickJS heap by
  `JSMemoryBytes` (default 10 MiB), call stack by `JSStackBytes` (default
  512 KiB), wall-clock time by `Timeout` (default 30s, ceiling 5m) via
  context cancellation and interrupt polling, counted helper calls by
  `MaxHelperCalls` (default 64, ceiling 256), return payload by
  `MaxOutputBytes` (default 2 MiB), and `ctx.emit` events by count and byte
  ceilings. Uncatchable limit/timeout errors abort JS execution even if plugin
  code wraps calls in `try/catch`.

## Helpers and credentials

Plugins only access helpers explicitly granted in `Permissions.Helpers`:

- `http.request(req)` and `http.stream(req, onChunk)`: Dispatched through an
  `HTTPTransport` (defaulting to `httpegress.Client` built from approved
  destinations). Header values of the form `{"secret":"name","prefix":"..."}`
  are resolved in Go only when `Permissions.SecretBindings` binds that secret
  setting, destination, and HTTP header name. For HTTP Basic, use
  `{"secret":"password","basic_user":"name"}`: Go builds
  `Basic base64(name:secret)` itself, so the plugin never sees the password.
  `basic_user` cannot contain `:` or control characters and cannot be combined
  with `prefix` or `suffix`. Redirects are rejected.
- `log.info/warn/error(msg, fields)`: Scrubbed through `redact.Redactor`
  before reaching `Logger`; failed redaction fails closed without forwarding
  original text.
- `crypto.sha256(data)`, `crypto.hmacSha256(key, data)`, and
  `crypto.randomBytes(n)`: Accept UTF-8 strings or `Uint8Array` and return
  `Uint8Array` (max 1 MiB input, max 4,096 random bytes).
- `time.now()`: Returns UTC Unix milliseconds.
- `ctx.deadline`, `ctx.cancelled()`, `ctx.emit(event)`, and `ctx.state`:
  Per-instance state (`MemoryStateStore`) is bounded to 64 keys, 16 KiB per
  value, and 64 KiB total in memory (lost on restart).

## Request correlation IDs

`RequestRegistry` allocates a cryptographically random 128-bit hex ID per call,
bound to `(pluginID, instanceID, operation, expiresAt)`. Unknown, expired,
reused, or mismatched completions return `ErrRequestID`.

## Limits and residual risks

This package is the isolated execution foundation only. It does not parse YAML
front matter (see [plugin metadata](plugin-metadata.md)), store plugins or
encrypted secrets in SQLite, implement domain adapters, or authorize UI user
actions. Containing first-party plugins in WASM does not make third-party
untrusted plugins safe to install without persistence, approval UI, and
domain-adapter validation.

The JavaScript engine's memory counter (in `qjs/quickjs.c`) can drift on
wasm32 because the size the allocator reports for a live block can change. It
now stops at zero instead of aborting, so a long-running plugin is no longer
killed with a false "memory limit exceeded". The hard memory limit is still
enforced by the WASM runtime. Regression test: `TestLongStringGrowth`.
