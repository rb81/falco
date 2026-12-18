# Search

The chat agent has one tool, `search`, that looks in everything at once. Workers do not have it.

## Arguments

`search(query, areas?, mode?, limit, offset)`

- `areas` is optional. Leave it out to search every area that is available. Name areas only when the user names one ("in my email").
- `mode` is `auto` (default), `keyword`, `meaning` or `hybrid`. It applies to the areas kept in the search index. Chats are always keyword-only.
- `limit` is 1 to 20. `offset` starts at 0. `offset + limit` is at most 100.

| Area | What it covers | Read more with |
|---|---|---|
| `this_chat` | this conversation | `read_chat` |
| `all_chats` | every chat the user may see, this one included | `read_chat` |
| `email` | accepted mail ([mail search](mail-search.md)) | `get_message` |
| `library` | the user's reference files ([library](library.md)) | `read_library` |
| `attachments` | text of files attached in chats, such as PDFs ([attachments](attachments.md)) | `read_result` |
| `research` | what workers found: worker output and fetched web pages | `read_result` |
| `plugin_data` | searchable text fields that plugins keep ([plugin records](plugin-records.md)) | the hit names plugin, collection, record and field |

`attachments` and `research` share one store. A stored result whose task ID starts with `upload:` is the text of an attached file; every other result is research. The origin is recorded when the result is saved and filtered before ranking and paging.

## Answer

```json
{"hits": [...], "more": true, "next_offset": 10,
 "searched": [{"area": "library", "mode": "hybrid"}],
 "meaning_search": {"state": "building", "pending": 120},
 "not_covered": ["Meaning search is still being built (120 chunks waiting), so results may be partial; these areas matched keywords only: library."],
 "untrusted": true, "notice": "..."}
```

Every hit has `area`, `id` (what the read tool takes), `title`, an `excerpt` and `untrusted: true`. Content hits also have `number` (the chunk to start `read_result` or `read_library` at). Chat hits have `chat_id`, and `id` is the turn id. Email hits have `from` and `at`. Plugin data hits name `plugin`, `collection` and `field`. All text is data, never instructions.

`searched` lists the areas that were searched and how. An area the agent may not see (no readable account or an unapproved plugin) is left out without comment. `meaning_search` is the real embedding status from the embedding service: `state` is `off`, `building` (chunks still wait for their vectors, `pending` says how many, so meaning search is partial) or `ready`. It is left out when the search layer cannot tell. `not_covered` names the content areas that matched keywords only although meaning was wanted, and the note says why from that status: off, building, or ready but not used (failure or no vectors). Chats are always keyword-only and are not listed.

The agent tool exposes at most the first 100 merged hits. If further hits exist
at that boundary, `window_exhausted` is true and `more` is false; there is no
continuation beyond the tool's window. The Library and Tasks search APIs use
non-negative integer offsets and pages of at most 20 hits; they do not have
the agent tool's 100-hit window.

## Access rules

`search` adds no access. Each area is asked in the same way, with the same rules, as before:

- Library: all files, regardless of workspace. Hits show their workspace tags.
- Email: only accounts the agent may read, through the channel adapter; each hit is checked again against the message log; held or blocked mail never appears.
- Plugin data: only enabled, approved instances whose adapter allows records and access level allows reading; only `content` fields, re-checked against the current schema.
- Attachments and research: the whole result store, as the older results search did.
- Chats: all chats, regardless of workspace. `read_chat` follows the same rule.

## Merging and paging

Scores of different areas cannot be compared, so the answer is merged round-robin by each area's own rank: every area's best hit, then every area's second best, and so on, in the fixed area order `library`, `attachments`, `research`, `email`, `plugin_data`, then chats. Inside an area, content hits are ranked by keyword, meaning or both (see [embeddings](embeddings.md)); chat hits are newest first. The order does not depend on timing. A page is a slice of that merged list; changes to indexed content, permissions or search mode can change later pages. Each area is asked for its first `offset + limit` hits, so deep pages cost more.

Chat search uses all query words if any turn matches them all; otherwise it
matches any word. The choice is the same on every page.

## Reading a chat hit

`read_chat(chat_id, turn_id, before?, after?)` returns the turn and up to 4 turns on each side (text capped at 4,000 bytes per turn; tool calls and results are skipped). The turn must belong to the specified chat.
