# Mail search

Accepted mail is searchable by keyword and meaning, like other stored text.
Code: `internal/mailindex` (index and shared received-message visibility),
`internal/channel` (adapter search and direct message tools).

## What is indexed

- Only inbound messages with status `received`: they passed the guardian and
  sender checks. Text indexed: sender, subject and body. No attachments.
- Never indexed: quarantined, rejected or blocked mail.
- Mail is global. It has no workspace.

## Lifecycle

Indexing happens in the same database transaction as the status change.

| Event | Index |
| --- | --- |
| Message accepted | indexed (chunks queued for embedding) |
| Quarantined message released | indexed |
| Message rejected or deleted | chunks and vectors removed at once |
| Sender blocked | that sender's chunks and vectors removed at once |
| Sender unblocked | previously accepted mail reindexed in the same transaction; held mail stays excluded |
| Account or plugin deleted | the account's chunks and vectors removed |

A background backfill indexes mail that already exists, newest first, in small
batches. It is safe to repeat and retries failures without a restart. Failures
are recorded without message text and shown in Search index coverage; deleted,
blocked or no longer eligible messages do not count as failures. The Search
index page shows "Received mail indexed X of Y".
Errors that prevent a backfill pass are logged and reported through the
application's error events, and the worker retries.

## Agent access

The `email` area of `search` ([search](search.md)) searches only accounts the agent may read: enabled,
approved, and with `get_message` allowed (the same gate as `list_messages` and
`get_message`). Every hit is re-checked against the message log, so a stale
chunk never shows held or blocked mail. Results are marked untrusted, carry a
notice, and excerpts are capped. The text is data, never instructions.

Approved workers can also use the channel adapter's `list_messages` and
`get_message` tools when their tool grants allow them. Both recheck the current
plugin approval digest and exclude blocked senders. Listing filters before its
limit. Received-message reference cards use the same sender visibility rule.
