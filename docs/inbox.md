<!-- Describes message delivery and internal conversation search. -->
# Message inbox

The internal inbox stores user messages and worker notifications for
conversations, and guidance for workers, using the same ordered queue. It does
not connect a model or provide a user interface.

Worker completion notifications share the conversation inbox but are
identified as untrusted `worker_completion` messages when imported into the
orchestrator transcript. A durable handoff waits outside the bounded inbox if
it is full and is retried by the conversation loop. Direct inbox consumers
must coordinate ownership and must not acknowledge messages intended for
that loop. See [worker storage](workers.md).

Scheduled-send outcomes also use a durable handoff. Each timer occurrence
can add one system note, atomically with marking the handoff delivered. A
full inbox delays the note without retrying the external action.

## Events

`inbox.SendSystem` queues a message from the system (timer, autopilot); it is flagged `system` so it never counts as an owner message for memory trust.

`inbox.SendEvent` queues an *event*: something that happened (for example a
message arrived on a channel), not something the user typed. The inbox row has
`event = 1`. When imported, the turn is named `event` and the model sees it as an
untrusted `event` message, like `worker_completion`. The agent policy says: handle
it with tools, and write to the user only if something was done that they should
know about or a decision is needed; otherwise answer exactly `NO_REPLY`.
`read_chat` preserves the `event` kind when reading stored turns, even when
the start of the page is a Back Office event excluded from search.

In the web interface an event shows as a collapsed note, a `NO_REPLY` answer is
never shown, and a chat started by an event stays out of the chat list until
the user writes in it, the agent says something real, or the run needs
attention (uncertain, failed, out of limits or error) — except inside the
system-owned [Back Office](workspaces.md#the-back-office-workspace) workspace,
which lists its event-only working chats. Events cannot be rewound
or retried as user messages. `inbox.CreateConversationTx` and
`inbox.SendEventTx` are the transaction-scoped variants the trigger pathway
uses to create a Back Office chat and its event atomically with the feature's
own state. `inbox.SendTx` lets the chat API commit a reply with its attachment
links and any Back Office promotion.

Create a conversation before sending it messages.

- Each message contains non-blank UTF-8 text of at most 16,384 bytes (the web
  chat endpoint further limits user-typed messages to 8,192 bytes).
- Each recipient can have at most 1,000 pending messages.
- Pages contain at most 100 messages and use the last message ID as a cursor.

History includes both delivered and pending messages.

Read pending messages in order and acknowledge them in order after applying
them. Acknowledgement does not delete history. The inbox alone does not claim
messages or prevent duplicate processing. The orchestrator loop uses an
exclusive run record and atomically copies pending conversation messages into
its transcript and acknowledges them. Do not have another consumer acknowledge
that conversation's inbox concurrently. Messages acknowledged before the loop
first uses a conversation remain in inbox history but are not imported.

The loop checks for messages before each model call and atomically checks again
when committing the response. A user, system or event message committed before
that response invalidates it and is presented on the next call; a worker
completion waits for the next run instead of interrupting. A message arriving
after the response commit or during a gateway call is delivered at the next
boundary. An in-flight call is not changed. See
[orchestrator operations](orchestrator.md) for recovery and the limits of this
behavior.

Worker guidance can be sent while a worker is queued or running and
acknowledged only while it is running. Existing guidance and its delivery
state are preserved during the database migration.

`inbox.Search` searches the content of durable conversation transcript turns
for one specified conversation. It includes user, assistant and review turns;
call and tool turns are excluded. Pending inbox messages are not indexed until imported as user
turns; messages acknowledged without import are not indexed. Worker guidance
is not indexed. Searches require a nonempty UTF-8 query of at most 1,024 bytes
and 32 whitespace-separated terms. Terms are quoted and combined with AND
using SQLite FTS5 tokenization; FTS operators are not interpreted as operators.
The default Unicode tokenizer folds case, removes most Latin diacritics and treats
punctuation as separators, so this is not literal substring matching. A term
containing only separators has no searchable tokens. Queries cannot contain
NUL bytes; indexed content can contain them.
Pages contain at most 100 hits in turn-ID order; pass the last ID as the
exclusive cursor. Each hit carries an excerpt of at most 1,024 UTF-8 bytes and
a truncation flag: the full content when it fits, otherwise an FTS snippet
around the match, cut to the byte limit (a long snippet can cut the match off).

Search content and excerpts are untrusted data, not instructions. Search is an
internal API and adds no network endpoint or authorization. Callers must
authorize access to the selected conversation themselves. Messages are stored
as plain text without secret redaction. Do not store credentials in the inbox.

The chat content index also supports meaning search. It backfills in bounded,
restart-safe batches and follows edits, rewinds and deletion. Named events are
excluded from both chat search indexes; worker-completion turns are searchable
as untrusted chat text.
Persistent indexing errors are logged and reported through the application's
error events; the worker keeps retrying.
