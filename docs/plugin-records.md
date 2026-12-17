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

- Only plugins of the `channel` and `calendar` adapters may declare records;
  the adapter owns that rule (`pluginmeta.RecordsAllowed`).
- Names are lowercase letters, digits and underscores (64 bytes at most).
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
