<!-- Documents the skills store and its integration boundaries. -->
# Skills store

`internal/skills` uses the shared SQLite schema — the skills tables were added
in schema version 5; the current schema version is 82. `Open(ctx, path)` opens a file
or `:memory:`, applies shared migrations and owns the connection; `Close()`
releases it. Alternatively, `New(db)` uses an already migrated caller-owned
database such as one returned by `storage.Open`; its `Close()` does not close
the database. The caller manages that database's lifetime and settings.
Recognized standalone version-1 skills records are preserved during migration.
See [storage](storage.md) for compatibility and rollback limits.

## Bundled text and preferences

- `SeedBundle(ctx, []CoreSkill)` atomically seeds or updates application-supplied
  IDs, opaque versions and core text. Only trusted application assets, including
  bundled first-party plugin frontmatter, may reach this method; it is not a
  user-facing tool. Versions are labels, not ordered
  numbers: the supplied bundle is authoritative, including same-version updates.
- Updates preserve preferences. Repeated seeding is safe. Omitted skills remain
  stored; an empty bundle does not delete anything. Duplicate IDs reject the
  entire batch.
- `SetPreferences(ctx, id, text)` writes only the separate preferences table.
  Empty text clears preferences. It cannot create a skill or overwrite its core.
- `Get(ctx, id)` and `List(ctx)` return core text and preferences in separate
  fields. New skills have blank preferences. Lists are sorted by ID and are
  empty on a new store.
- `Has(ctx, id)` checks bundled availability without reading core text or
  preferences. It does not establish role or tool eligibility.
- Reading or editing an absent skill returns `ErrNotFound`. Invalid data returns
  `ErrInvalid`; neither operation creates an absent skill.

All text must be valid UTF-8 without NUL bytes. Limits are measured in bytes:
IDs and versions 128, core text 65,536, preferences 16,384, and 256 skills per
bundle transaction. IDs cannot have surrounding whitespace; IDs, versions and
core text cannot be blank. Oversized input is rejected, never truncated.

## On-demand worker loading

This package stores data only. It does not authenticate callers or establish
trust in a bundle. Bundled first-party plugin frontmatter can be trusted as an
application asset. Third-party plugin instruction text remains untrusted and
must not be passed to `SeedBundle` as policy. Application wiring must keep bundle
updates away from user, model, third-party plugin and network input.
Database access itself is not a security
boundary; code or users with direct database access can change stored cores.

`runner.NewWithSkills` opts workers into loading. Supply the same file-backed
worker, result and skill database, the worker dispatcher, and trusted
`[]runner.SkillAssociation` configuration. Each association names a bundled
skill ID and an exact `tooldispatch.Binding`. The constructor copies and checks
bindings against the dispatcher's immutable configuration. Configuration does
not approve tools. Never build associations from model output, third-party
metadata, discovery results or preference text.

No skill text enters the first model request. `Request.SkillIndex` lists only
configured IDs whose bundled core exists and whose associated dispatcher tool
is currently approved and in this running worker's scope. It reads availability,
not instructions or preferences. The index exposes the associated tool alias
so the model can discover IDs for `load_skill`. Unassociated, missing,
unapproved and out-of-scope skills are omitted.

A worker may explicitly call
`load_skill` with only `{"skill_id":"research"}`, or invoke a tool with a trusted
association. Both triggers require current dispatcher approval and the
associated alias in the running worker's stored scope. Explicit loading does
not execute the external tool; related loading happens after authorization,
before execution. Explicitly loading a missing skill, invalid text or denied
policy fails that call without dispatching the tool: the error goes back to the
model as an ordinary tool failure, and the run ends only after three
consecutive tool failures — or at once if the load hit the context limit. A tool whose related skill
does not exist (a plugin that ships none, such as a file account) simply runs
without one. Loads count toward tool-call and repeat limits.
`load_skill` is reserved and cannot shadow an external binding.

Loaded skills enter `runner.Request.Skills`, not tool-result text. The codec
emits core text as subordinate developer instructions and preferences as
editable user instructions. It does not promote load-result history to policy.
Approval and scope are rechecked for every model call that exposes the index,
loaded text or reload placeholders. The
dispatcher holds its revocation guard throughout loading, related execution
and that inference. Injected models and preparation callbacks must
not re-enter that dispatcher, including approval or revocation methods.
Revocation waits for admitted inference; a stuck model can delay it. Worker
state is still a snapshot, not a database lock against stop or state changes.

All retained skill fields count toward the worker's history ceiling
(`historyCeiling()`: 512 KiB without pruning, 8 MiB with the pruning the app
always enables), as does the exact JSON content of the index and placeholders.
The codec separately caps each encoded worker request at 512 KiB.
Eviction replaces text with `Request.SkillPlaceholders` entries containing
`skill_id` and `reload_tool: "load_skill"`. The codec tells the model to reload
before relying on those instructions. Each ID is at most 128 UTF-8 bytes,
each metadata list has at most 256 entries, and neither list contains core
text or preferences. Markers never grant access: current approval, scope and
stored availability are checked again. Denied or missing IDs disappear from
the current index, text and markers. Reload removes that ID's marker and reads
current core text and preferences.

A newly loaded skill cannot be evicted until a model request actually receives
it. The runner checks its budget again after adding the paired tool result,
including result ID, arguments and both call-ID copies. If that result, later
guidance or metadata prevents delivery, the run returns `ErrLimited` with the
`ContextLimit` outcome instead of silently replacing an unseen successful load.
The same protection applies to related auto-loads. An external call may already
have executed, and a result may already be stored, before this limit is known;
the limit cannot undo side effects.

The worker's fixed 80% trigger and 60% target apply only to this local
skill-text eviction. Configurable central pruning **is** implemented in
`internal/ctxprune` (see [ctxprune](ctxprune.md)): the app enables it on the
runner via `Runner.SetPruning`, built from the saved prune trigger/target
settings. Delivered oldest text is replaced toward the
target when possible; protected loads and bounded metadata may prevent reaching
it. If even metadata and protected text cannot fit the hard ceiling, the run
returns a context limit rather than silently dropping reload markers.

Transcript history is not pruned or rewritten. Historical call arguments can
retain IDs authorized earlier, but do not grant current access or reload text.
The codec preserves valid historical `load_skill` pairs when revocation leaves
the current index empty; it does not advertise or authorize new loads.
Evicted text stays absent until a new explicit or associated invocation.
Eviction never changes stored preferences. Skill context and markers are
run-local and are not replayed after restart.

The default `runner.New` does not load skills.
`runner.Request.CoreSkillLoading` records constructor opt-in even when the
current index is empty. The default runner leaves it false: an external alias
named `load_skill` keeps ordinary tool behavior and cannot acquire core metadata,
the core schema or historical core-load replay privileges from its name.

Workers reach the bundled help files (the `help/` IDs — a separate reference set from skills) through the reserved `search_help` and `read_help` core tools, backed by the same store; see [the help center](help-center.md) and [runner](runner.md).

Orchestrators cannot
load these external-tool skills and gain no external tools. There is no
persisted enabled flag or metadata-derived role policy; the trusted constructor
configuration, dispatcher approvals and worker scope are the eligibility
boundary.

## Chat-agent skills for internal tools

The chat agent (the orchestrator loop) has a separate skill path for its own
internal tools. At startup `internal/app` seeds the bundled core skills
(`CoreSkills`, currently `document-create`) into the same store with
`SeedBundle`, and builds the loop with
`orchestrator.WithSkills(store, map[skillID]tool)`, binding each skill ID to
one internal orchestrator tool (`document-create` to `document_create`).
`WithSkills` keeps only entries whose tool is a known internal tool name and
drops every other entry, so skills for external or MCP tools can never be
configured; if nothing valid remains, or the store is nil, `load_skill` is
neither listed nor callable. `NewLoop` additionally requires the skills store
to share the file-backed conversation database.

With the option set, `tools()` offers `load_skill` and appends the available
skill IDs to its description. Calling it with `{"skill_id":"document-create"}`
returns the seeded core text and the user's preferences as separate fields; the
reply is stored as the tool result like any other call, so context pruning can
later replace it with a reload hint that points back to `load_skill` and the
same `skill_id`. An unknown or unbound `skill_id` is a plain error. (On the
worker side a loaded core is emitted as a subordinate developer instruction; the
chat loop keeps the reply in the transcript as a tool result.) Workers never
load these internal-tool skills; the worker path above is unchanged.

Skills and help files are two different layers: a **skill** is a short set of
always-on rules that enters the context when loaded, while a **help file** (a
`help/…` ID in the same store, seeded separately by `internal/help`) is a
longer reference document that the agent finds with search area `help` and reads
on demand with `read_help` — see [help center](help-center.md). Help files are
never injected as instructions.

Run focused tests with
`go test ./internal/skills ./internal/runner ./internal/tooldispatch ./internal/chatcompletions ./internal/orchestrator`.
