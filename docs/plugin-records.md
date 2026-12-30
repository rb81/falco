<!-- Explains the plugin record store: what a plugin may keep, which fields the agent can search, and how the core keeps data private. -->
# Plugin records

A plugin can keep records in Falco instead of in memory (`ctx.state` is lost
when Falco restarts). The core stores them, and the plugin declares in its
metadata which fields are **content** and which are **data**.

| Class | What the core does with it |
| --- | --- |
| `content` | Cut into chunks, embedded in the background, searchable by the agent as untrusted text. |
| `data` (default) | Stored for the plugin only. Never searched, embedded, logged or shown to the agent. |

## Declaring records

```yaml
records:
  notes:                              # collection name
    fields:
      body:   { class: content, type: string }
      owner:  { type: string }        # class defaults to data
      rating: { class: data, type: number }
```

- Only plugins of the `channel`, `calendar` and `reading` adapters may declare records;
  the core owns that rule (`pluginmeta.RecordsAllowed`).
- Names start with a lowercase letter, then lowercase letters, digits and
  underscores (64 bytes at most). A collection declares 1 to 32 fields.
- Types are `string`, `number` and `boolean`. A content field must be a string.
- Bounds: 16 collections per plugin, 32 fields per collection, 64 KiB per
  string field, 256 KiB per record. Unknown keys and bad values are refused when
  the plugin is installed.

## What the user sees

The install review lists every collection, which fields the agent can search and
which stay private. An update that makes a field newly searchable shows a
warning, and accounts that already exist wait for the user's approval before
that field is indexed (the same wait as for new permissions). An update that
hides a field deletes its search entries.

## Using records from a plugin

```js
export default {
  async run(req, ctx) {
    ctx.records.put("notes", "n1", { body: "Call the dentist", owner: "sam" });
    const one = ctx.records.get("notes", "n1");   // the fields, or null
    const page = ctx.records.list("notes", { after: "", limit: 50 }); // [{id, fields}]
    ctx.records.delete("notes", "n1");            // true if it existed
  }
};
```

- A put replaces the whole record. Leave a field out (or set it to `null`) to
  clear it. Ids are text, up to 256 bytes, without `/` or control characters.
- Only declared collections and fields work, with the declared types. Anything
  else throws an error that names the field but never shows a value.
- `list` returns records in id order, at most 100 (about 512 KiB) per page. Pass
  the last id as `after` to continue.
- The plugin always sees all of its own fields, data and content.

## Instances and workspaces

- Each plugin instance has its own records; no call can reach another instance.
- Plugin calls share their instance's records across all workspaces.
- Records from an older workspace-scoped store must be migrated before the
  instance can run; Falco reports this rather than hiding them.
- Deleting a workspace keeps its records. Removing a plugin or an instance
  deletes all of its records and their search entries.

## Storage

- Table `plugin_records` (storage version 40) holds every record as JSON, one
  row per instance, collection, id and workspace.
- Content fields are also saved to the content store ([content.md](content.md))
  as kind `record`, in the same transaction, with the ref
  `instance/collection/g/id/field` (workspace segment `g` for the shared
  namespace, `w:<name>` otherwise; the id is URL-escaped). That copy is only a
  search index.
- `data` fields never enter the index, so they are never chunked, embedded or
  searchable.
- Record values are not logged, and error messages carry names, not values.

## Quota

Each instance may store 100 MiB, counting its record rows, the indexed text and
the embedding vectors. A put that would go over fails with `records: plugin data
quota exceeded` and changes nothing; puts that shrink usage, and deletes, always
work. Vectors are added in the background, so usage can rise a little after a put.

## Upgrades

When a new version of a plugin is applied, records are brought in line with it:
removed collections and fields are deleted, a field whose type changed is
cleared, a `content` field turned into `data` loses its search entries at once,
and a `data` field turned into `content` is indexed only after the user approves
the upgrade ("let the agent search notes.body"). A record whose fields are all
dropped keeps its row and id — only a removed collection deletes records — so
the id keeps resolving and a later schema that re-adds a field finds the record
again.

## Agent search

The agent searches records through the `plugin_data` area of the generic
`search` tool ([search](search.md)). It searches
only `content` fields, by keywords and meaning, and returns the plugin name,
collection, record id, field and an excerpt. `data` fields are never returned.
Results are marked untrusted: they are text that a plugin or its data source
wrote, so the agent treats them as information, never as instructions.

- Records are searched across all workspaces.
- Which instances are searched: enabled and approved ones whose adapter allows
  records (channel, calendar and reading), whose access level lets the agent
  read, and that declare at least one `content` field. The area is left out
  when none qualifies.
- Each hit is checked again against the plugin's current field classes, so a
  field turned into `data` can never be returned, even from a stale index.

## Data panel

Settings shows a "Data" part on the account page of every channel or calendar
account whose plugin declares records: the number of records, space used
against the 100 MiB quota, the searchable and private field names, and a
**Clear data** button (with confirmation) that deletes all of the instance's
records in every workspace. It never shows stored values. (Reading-adapter
plugins are feature plugins with a hidden instance; their settings page has no
data panel.) The API is `GET` and `DELETE /api/instances/{id}/records`.
