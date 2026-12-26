# External tool authorization

The `Policy` type in `internal/toolpolicy` is a deterministic, in-memory core
for authorizing external tools, independent of discovery, networking and UI.
The package also provides a SQLite-backed `Store` (see
[Persistent approvals](#persistent-approvals)). A newly discovered
tool is denied unless code explicitly calls `Policy.Approve` for it. Server
filters or search results—including Exa results (see [MCP adapter](mcp.md))—do not grant approval.

An approval binds to all of the following:

- A stable server identity supplied by the caller. Use an identity that
  distinguishes server instances; do not use a display name or a temporary
  connection identifier.
- The exact, case-sensitive tool name.
- The tool version string.
- The exact JSON bytes of the complete tool definition. Include every field
  relevant to invocation, such as the input schema. The definition must be a
  valid JSON object. Byte differences, including whitespace or key order, need
  a new approval; this conservative rule requires reapproval for any
  byte-level change, including non-semantic re-encoding.

Inputs are bounded to keep untrusted discovery data from causing unbounded
validation work or retained state:

- Each server identity, tool name and version is at most 256 UTF-8 bytes.
  Server identities and names must be nonempty; an empty version is allowed.
  Identifiers containing NUL, invalid UTF-8 or surrounding whitespace are
  rejected.
- A complete JSON definition is at most 64 KiB and must be valid UTF-8 and a
  valid JSON object.
- One policy retains at most 4,096 distinct approvals. Approving an already
  approved reference is idempotent even at the limit. A new approval beyond
  the limit returns `toolpolicy.ErrApprovalLimit`; invalid or oversized
  references return `toolpolicy.ErrInvalidTool`. `Authorize` denies both.

For example:

```go
import (
    "encoding/json"

    "falco/internal/toolpolicy"
)

policy := &toolpolicy.Policy{}
tool := toolpolicy.Tool{
    ServerID:   "configured-server-17",
    Name:       "lookup",
    Version:    "2",
    Definition: json.RawMessage(`{"description":"Look up a record","inputSchema":{"type":"object"}}`),
}

if err := policy.Approve(tool); err != nil {
    // Handle an invalid tool reference.
}
allowed := policy.Authorize(tool)
```

`Authorize` denies invalid references and anything not explicitly approved.
Its result is a point-in-time decision: a concurrent revocation may happen
immediately after it returns. To prevent a dispatch from racing with
revocation, the integration must coordinate authorization plus dispatch as one
operation, and revocations must use the same synchronization mechanism — for
example, hold an application-level guard from the authorization check through
dispatch and require revocation to take that guard too. Do not treat a prior
`true` result as a lasting grant.
`Revoke` removes one exact approval; `RevokeTool` removes every version and
definition for a server tool; `RevokeServer` removes all approvals for one
server. Policy operations are safe to make concurrently, and the zero value
denies by default. Policy state is in memory only; applications that need
approvals to survive restarts can persist and restore them with the
SQLite-backed `Store` described under
[Persistent approvals](#persistent-approvals).

`Policy` makes the decision only: it does not discover tools, authenticate
server identity, persist approvals, execute tools, or coordinate with an
orchestrator or UI. The package's `Store` records discovery and persists
approvals. Integrations must use the same validated definition for
approval and authorization checks, and must not treat a discovery or filtering
result as approval.

The separate [worker tool dispatcher](tool-dispatch.md) owns a policy and
coordinates its revocations with injected executor calls. It does not connect
external services.

## Adapter-defined tools

MCP servers advertise their own tools, so each one needs per-tool approval.
Other adapters (calendar) define the tools themselves; there the instance's
access level is the approval, and the adapter records and approves exactly the
tools that level allows. See [calendar](calendar.md).

## Persistent approvals

`toolpolicy.Store` (`NewStore(db)`) persists discovered tools and explicit user
approvals in the `mcp_tools` SQLite table:

- `RecordDiscovered(ctx, serverID, tools)` stores a complete server tool list.
  Newly discovered tools start with `approved = 0`, existing tools lose approval
  automatically if their version or definition digest changes, and tools no
  longer advertised by the server are removed.
- `Approve`, `Revoke`, `RevokeTool`, and `RevokeServer` update durable approval
  flags for exact identities and definitions.
- `LoadApproved` returns only tools whose `approved = 1`, parent
  `plugin_instances.enabled = 1`, and `approved_digest` matches the installed
  plugin digest; `LoadPolicy` builds an in-memory `Policy` from exactly those
  tools.
