# Usage

`internal/usage` is a small ledger of the tokens each model call used. The chat
screen uses it to show how full the context is and roughly what a conversation
cost. Prices are applied only when shown; the ledger stores the provider's own
token counts.

- **Record:** one row per call: conversation, worker (empty for the agent),
  model, input and output tokens. Negative counts or an empty model are
  ignored. A failed write must never fail the call, so callers may ignore the
  error.
- **Conversation:** totals per model for the agent and all its workers. The
  last request size is the agent's own, which is the context in use.
- **Worker:** totals and last request size for one worker.
- **Delete:** removes a conversation's rows when it is deleted.

Reporting queries:

- **Overview:** totals for the agent (rows with no worker) and for each worker
  (newest 100 that used anything), with model calls and tokens per model.
  Tool calls are counted from existing records: the agent's `call` turns in
  `conversation_turns` and each worker's `tool_call` entries in
  `worker_call_logs`. The Usage tab in the settings shows this, with costs
  estimated by the web layer; the overview carries each worker's stored goal
  verbatim and the web layer redacts (removes known secrets from) it before
  answering, like other worker text. Deleting a conversation removes its usage
  rows, so the agent's totals cover what is still kept; its tool-call count
  covers the same conversations.
- **Daily:** the chart window as `start` and `end` days plus the per-day
  totals (UTC day, calls, tokens in and out) inside it, oldest first, with
  days that had no call omitted. The window ends at the newest day with use
  and starts at the first day recorded, capped at the caller's `days`
  argument (30 when unset; the Usage tab passes 30), so a new installation
  and one not used for weeks both show their history. The Usage tab draws it
  as one column per day, tokens in and out stacked, scaled to the busiest
  day, and fills the quiet days itself.

The `model_usage` table is created by `New`, and the worker column is added to
older databases. It sits outside the main schema migration because it is
optional and only ever grows.
