# Memory

The memory bank holds what the agent was told to keep, or decided to keep.
It is separate from search, which already lets the agent find past chats and
other content.

- Package: `internal/memory`. Tool: `memory` (`internal/orchestrator/memory_tool.go`).
- Page: Memory (main navigation, `#/memory`) — a searchable table, 25 per page,
  with a detail view (`#/memory/<id>`), add and edit forms (`#/memory/new`,
  `#/memory/<id>/edit`) and a row menu.
- The suggestion switch and count are in Settings > Memory.

**Only the agent sees memories.** Workers never get the tool or the notes. The
agent decides what to pass on in its instructions to a worker.

## A memory

Title, event (the context), description, when to recall it, an expiry
(`forever`, a length such as `30 days`, `2w`, `1 year`, or a date; at most about
ten years; dates in the past are refused), a weight (-2 to 2, neutral at 0),
origin (`owner` or `agent`), a source note and an `external` flag. The bank
holds at most 2000. Active memories are mirrored into the content store (kind
`memory`) so they are found by meaning and by keyword. No other search area
reads that kind.

Status: `active`, `pending` (waiting for the owner), or `archived`. Ended
memories are archived. Archived memories are deleted after 30 days. The
sweep runs lazily, at most once a minute. Edits keep older wordings as
versions (20 per memory) until the memory is deleted. The Memory page's detail
view can show the current wording and older versions for active, pending and
archived memories; it loads history on request and shows an explicit empty or
error state when needed.

## The tool

One tool, `memory`, with an `action`: `list`, `search` (keyword),
`find` (by meaning, falling back to words), `read`, `add`, `update` and `archive`. The agent
can archive but never delete; only the owner can delete, from the page. Omitted
fields on `update` keep their old values, including the expiry. The tool
needs a conversation and refuses without one. The owner may edit archived
memories (for example to renew the expiry before restoring). A text-only edit
of an expired archived memory may keep its unchanged past expiry; restoring
still waits for a future expiry, and a new expiry in the past is refused. The
on/off switch controls suggestions only; the tool stays available.

## Trust

A write is saved as `pending` and marked `external` when, since the owner's last
message, the conversation has seen a worker result, an event, or any tool result
other than the agent's own safe tools (`memory`, `load_skill`,
`worker_profiles`, timers, `presentation_card`).

Autopilot notes are system notes
(`inbox_messages.system = 1`), and a trigger's event message (a timer fire, an
accepted inbound message) is an event (`inbox_messages.event = 1`). Neither is
an owner message, so neither resets this check, and both count as outside
content themselves: a timer's text may
have been written while the agent was handling outside content. Outside content could be
trying to plant an instruction.

Pending memories are never suggested; the owner
approves or rejects them on the Memory page, in the central approval carousel
that pops up over any screen, or on the Review page. Memories reach the model
as labelled, quoted notes in the user role, never as instructions. Weights can
only be changed by the owner.

## Suggestions

With each new owner message, Falco searches the bank by meaning and tells the
agent about up to `n` memories (default 3, 1 to 5) that may matter. The message
and the start of the agent's last reply form the query; messages with fewer
than two meaningful words (stopwords and very short words don't count) are
skipped. Suggested memories go into a small
per-conversation cache (10 entries, 32 KB) so the agent can read them without
searching. A memory already in the cache is not suggested again. Weight shifts
ranking by two places per step. The owner can turn suggestions off; the agent
can still search.

**Threshold.** Scores from the local models are compressed: unrelated text
still scores 0.4 to 0.7. So a suggestion needs a score of at least 0.60 and
must stand out from the mean score of the other memories by 0.065 (this lift
check applies only when at least four memories were searched). With fewer, only
the floor applies. This
was measured on invented fixtures (`internal/memory/calibrate_test.go`, run with
`FALCO_TEST_LLAMA` and `FALCO_TEST_MODEL`): the test embeds 5 relevant and 5
unrelated probe messages against the default model (Granite) and fails if it
misses more than 1 relevant message or gives more than 3 wrong suggestions. Run
it with your own model file to see the scores for your setup. A wrong
suggestion costs little, because the agent is told the notes may not apply.
The sample is small, so treat the numbers as a guide.

Without meaning search, a keyword fallback needs two shared words. Its stopword
list is English only.

The suggestion note is capped at 3,500 bytes. Its separate
`memory_suggestions` message label is counted too. The loop reserves up to the
note-plus-label size (also capped at one eighth of the configured context) while
choosing history, then limits the note to the room actually available. In a
small or nearly full context, it may include fewer complete suggestion lines or
omit suggestions; it retries without the optional reserve if that reserve
would otherwise block inbox delivery or a fitting conversation. Suggestions
never make an otherwise fitting chat fail.

## Privacy and deletion

Memories are embedded like other content, so with an inference provider for
search the memory text and the per-message suggestion query are sent to it; the
provider consent lists this. Deleting a memory on the page removes the memory,
its versions and its search entries. Older backups of Falco still hold it, and
removal from the full-text index is logical until it is rewritten. Memory text
is shown to the owner as stored, as plain text.

## Page API

`GET /api/memory` (filters `status`, `q`, `offset`), `POST /api/memory`,
`PUT /api/memory/{id}`, `PUT /api/memory/{id}/weight`,
`POST /api/memory/{id}/{approve|archive|restore}`,
`GET /api/memory/{id}/versions` (older wording, newest first),
`DELETE /api/memory/{id}`,
`PUT /api/memory/settings`.
