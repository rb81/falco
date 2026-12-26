# AGENTS.md

Rules for AI agents working on Falco. Apply them to every change.

**Falco** is a personal AI agent that runs on the user's own computer. The user
chats with it in a browser; for bigger jobs it starts background workers. Data,
keys and chat history stay on the user's machine. It is a public, open-source
project written in Go (module `falco`, Go 1.26+) with a plain HTML, CSS and
JavaScript front end embedded in the binary. Run it with `go run ./cmd/falco`.

## Startup: do this before searching or editing

1. **Read `docs/INDEX.md`.** It maps every package and doc to a one-line purpose.
   Do not grep or list the whole tree first.
2. **Pick the package and docs for the task**, read those docs, then open only
   the code they point to. Search the tree only if the index does not answer.
3. **Read the rules for the area you will touch** (table below) before changing it.
4. **Run `go run ./cmd/mkindex -check`.** If it fails the index is stale: run
   `go run ./cmd/mkindex` and carry on.
5. **Run `git status --short`** so you know what is already changed.
6. Do not read or edit `internal/pluginrt/qjs/` (the vendored script engine).

| Area | Read first |
| --- | --- |
| Anything in `internal/web/static` | `docs/design-language.md` (Quick rules at the top) |
| Plugins, adapters, `internal/bundled` | `docs/adapters.md`, `docs/plugins.md`, `docs/plugin-metadata.md` |
| The core never names a plugin or vendor | `docs/architecture-rules.md` |
| Agent and workspace instruction text | `docs/instructions.md` (workers never receive it) |
| Anything else | the doc the index lists for that package |

## Finish: do this before you call a task done

1. Run the tests for what you changed (`go test ./internal/<package>`), and
   `go test ./internal/arch ./internal/web` if you touched core, adapter or web code.
   Fix and repeat until they pass.
2. Update the docs for every module you changed, in the same change.
3. If you added, removed or renamed a package, doc or front-end file, or changed
   a package comment, a file's header comment or a doc's title or first
   paragraph, run `go run ./cmd/mkindex` and keep the new `docs/INDEX.md` with
   the change. Details: `docs/project-index.md`.

## Rules

1. **Keep it simple.** Choose the simplest design that works. Use a complex solution only when it is clearly necessary, and say why in a comment or the docs.
2. **Comment everything for humans.** Every file has a header comment saying what it is for; every package has a package comment whose first sentence says what it is (the index shows it). Every function has a plain-language comment explaining what it does and why. A new reader should follow the logic without outside help.
3. **Document every module.** Add or update its documentation in the same change. Use simple language and be as short as possible without losing meaning.
4. **Test every module.** Write tests and run them. Fix and repeat until they pass.
5. **Verify before finishing.** Do not call a feature complete until it is secure and stable. Check error paths, failure handling and security-sensitive behaviour. Do not claim guarantees the design does not provide.
6. **No shortcuts.** Find the best solution, not just the easiest (unless the easiest is also the best). Fix root causes.
7. **Use current information.** When integrating with a third-party service, look up its latest documentation and behaviour. Do not rely on memory.
8. **Keep the repository clean and public-safe.** Code, comments, README, docs, tests, examples and commit messages must never reveal conversations between agent and developer, internal plans, local paths, private details, credentials or anything the owner would not want public. Keep private material in the ignored `.local/` folder only.
9. **The adapter is the only door.** A plugin reaches the core only through its adapter. The adapter owns the rules: fixed operations, input and output checks, access levels, limits and error mapping. It stays plugin-agnostic: no plugin id, vendor name or provider-specific field in adapter, web or app code (`internal/arch` enforces this). Adapters find their plugins by the `adapter:` field in plugin metadata, never by id. Plugin-specific features are declared by the plugin (name, input schema, risk class) and passed through the adapter generically; the adapter validates and gates them but never interprets them. A plugin can never weaken its adapter. Details: `docs/adapters.md`.
10. **UI work follows the design language.** Read `docs/design-language.md` before changing anything in `internal/web/static`. Use its tokens, components and feedback rules (toast, inline notice, status light), keep WCAG 2.2 AA, and update that document when the language changes. Do not add raw colours, sizes or radii; `internal/web/design_test.go` enforces this.

## Building a new component

A component is a Go package under `internal/` with its own doc page. Follow
these steps in order:

1. **Create the package.** One directory under `internal/`, named for what it
   does (snake_case, no vendor or plugin names). Every `.go` file opens with a
   header comment saying what the file is for. The package clause has a package
   comment whose first sentence says what the package is — `docs/INDEX.md`
   shows it.
2. **Write the doc page first.** Create `docs/<name>.md` with a `# Title` and a
   first paragraph that says what the package does and where its code lives.
   Keep it short; add detail only where a reader needs it. Reference it as
   `docs/<name>.md` in the package comment so `mkindex` links them.
3. **Depend inward.** A component may import other `internal/` packages but
   never `cmd/`. The core never names a plugin or vendor; if the component
   touches plugins, it goes through an adapter (rule 9).
4. **Write tests.** Every behaviour the doc claims needs a test in the same
   package. Run `go test ./internal/<package>` until it passes.
5. **Wire it in `internal/app`.** If the component needs to be reachable from
   the running application, `internal/app` constructs and connects it. Keep
   wiring in `internal/app`, not in the component itself.
6. **Finish.** Run `go run ./cmd/mkindex` (new package or doc), then the tests
   from the Finish routine above.

## Writing a plugin

Plugins are single-file JavaScript ES modules with YAML front matter, executed
in a sandboxed QuickJS runtime. The adapter owns the rules; the plugin declares
its capabilities within them. For a step-by-step guide, read
[`docs/writing-plugins.md`](docs/writing-plugins.md). The reference docs are
[`docs/plugin-metadata.md`](docs/plugin-metadata.md) (metadata format),
[`docs/adapters.md`](docs/adapters.md) (adapter contract) and
[`docs/plugin-runtime.md`](docs/plugin-runtime.md) (runtime limits).
