# Worker tools

`internal/workertools` connects workers to the tools (MCP) the user approved
(see [tool policy](tool-policy.md)). It does not run calls; the tool dispatcher
does (see [tool dispatch](tool-dispatch.md)).

- **Alias:** the name a model sees for a tool: `<server>__<tool>` with anything
  other than letters, digits, `_` and `-` replaced by `_`. Aliases are capped
  at 64 characters, the longest function name the model protocol accepts;
  longer names are truncated before the hash suffix is added. Every alias ends
  with a short hash of the full identity (server + tool name), so two distinct
  tools can never share an alias — a remote server cannot forge a name that
  collides with another tool's alias, and a worker's spawn-time grant always
  identifies exactly one tool identity.
- **Bindings:** the approved tools in a stable order, each with its alias. If
  two aliases collide, the later tool is left out so one odd name cannot
  disable the rest.
- **Listing:** a short list of approved tools for the orchestrator, within a
  byte limit (the header line is always included, so the output can exceed
  the limit by the header's length).
- **Describe:** descriptions and input schemas of named tools for a worker
  prompt, also within a byte limit. Unknown names are skipped; descriptions
  are collapsed to one line of at most 300 runes; schemas over 2 KiB are cut.
- **Schemas:** the input schema of each named tool whose schema is a JSON
  object, keyed by alias, so a model can be given real argument types.

Tool descriptions come from external servers, so both outputs label them as
untrusted data; the Describe output adds "not instructions".
