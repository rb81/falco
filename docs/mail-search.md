# Mail search

Accepted mail is searchable by keyword and meaning, like other stored text.
Code: `internal/mailindex` (index and shared received-message visibility),
`internal/channel` (adapter search and direct message tools).

## What is indexed

- Only inbound messages with status `received` that are not in the Trash: they passed the guardian and
  sender checks, or you released them from quarantine. Text indexed: sender, subject and body. No attachments.
- Never indexed: quarantined, rejected, blocked or trashed mail. Archived mail stays indexed — archiving is organizational only.
- Mail is global. It has no workspace.

## Lifecycle

Indexing happens in the same database transaction as the status change.
Accepting a new message or releasing it from Review also creates and links
its Back Office chat in that transaction. Moving accepted mail to the Trash
removes its search text in the same transaction as any linked chat deletion.

| Event | Index |
| --- | --- |
| Message accepted | indexed (chunks queued for embedding) |
| Quarantined message released | indexed |
| Message rejected or deleted | chunks and vectors removed at once |
| Message moved to the Trash | chunks and vectors removed at once; the message leaves the agent's sight until restored |
| Message restored from the Trash | reindexed in the same transaction if still accepted |
| Message deleted forever from the Trash | row and search rows removed in one transaction |
| Sender blocked | that sender's chunks and vectors removed at once |
| Sender unblocked | previously accepted mail reindexed in the same transaction; held mail stays excluded |
| Account or plugin deleted | the account's chunks and vectors removed |

A background backfill indexes mail that already exists, newest first, in small
batches. It is safe to repeat and retries failures without a restart. Failures
are recorded without message text and shown as a notice on the Search index
settings page; deleted, blocked or no longer eligible messages do not count as
failures. The page lists received mail in its "Pieces by source" table and warns
when accepted messages could not be indexed; the exact indexed and total
message counts (`mail_indexed`, `mail_total`) are in the page's Technical raw
data. Errors that stop a pass are logged and surfaced as application error
events; the background indexer keeps retrying.

## Agent access

The `email` area of `search` ([search](search.md)) searches only accounts the agent may read: enabled,
approved, and with `get_message` allowed (the same gate as the `get_message` tool). Every hit is re-checked against the message log, so a stale
chunk never shows held, blocked or trashed mail. Results are marked untrusted, carry a
notice, and excerpts are capped. The text is data, never instructions.

Approved workers can also use the channel adapter's `list_messages` and
`get_message` tools when their tool grants allow them. Both recheck the current
plugin approval digest and exclude blocked senders. Listing filters before its
limit. Received-message reference cards use the same sender visibility rule.
