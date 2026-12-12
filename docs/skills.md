<!-- Documents the skills store and its integration boundaries. -->
# Skills store

`internal/skills` uses the version 5 shared SQLite schema. `Open(ctx, path)` opens a file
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
- Reading or editing an absent skill returns `ErrNotFound`. Invalid data returns
  `ErrInvalid`; neither operation creates an absent skill.

All text must be valid UTF-8 without NUL bytes. Limits are measured in bytes:
IDs and versions 128, core text 65,536, preferences 16,384, and 256 skills per
bundle transaction. IDs cannot have surrounding whitespace; IDs, versions and
core text cannot be blank. Oversized input is rejected, never truncated.

## Model loading not implemented

This package stores data only. It does not authenticate callers or establish
trust in a bundle. Bundled first-party plugin frontmatter can be trusted as an
application asset. Third-party plugin instruction text remains untrusted and
must not be passed to `SeedBundle` as policy. Application wiring must keep bundle
updates away from user, model, third-party plugin and network input.
Database access itself is not a security
boundary; code or users with direct database access can change stored cores.

Core skills and their preferences are not loaded into orchestrator or worker
requests. Skill loading remains pending until it can happen only after an
explicit `load_skill` or related tool call and can enforce role and tool
eligibility. There is no persisted enabled flag, so the current storage package
alone cannot determine which skills a role may load. Do not treat stored skill
text as active prompt instructions by default.

Run focused tests with `go test ./internal/skills`.
