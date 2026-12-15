# Worker tools

`internal/workertools` connects workers to the tools (MCP) the user approved
(see [tool policy](tool-policy.md)). It does not run calls; the tool dispatcher
does (see [tool dispatch](tool-dispatch.md)).

- **Alias:** the name a model sees for a tool: `<server>__<tool>` with anything
  other than letters, digits, `_` and `-` replaced by `_`. If a name changed or
  exceeds 64 characters, a short hash of the real identity is appended so
  different tools stay different.
- **Bindings:** the approved tools in a stable order, each with its alias. If
  two aliases collide, the later tool is left out so one odd name cannot
  disable the rest.
- **Listing:** a short list of approved tools for the orchestrator, within a
  byte limit.
- **Describe:** descriptions and input schemas of named tools for a worker
  prompt. Unknown names are skipped; schemas over 2 KiB are cut.

Tool descriptions come from external servers, so both outputs label them as
untrusted data, not instructions.
