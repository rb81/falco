<!-- Describes the system notification service: the notices table, the agent's notice tools and the hidden-chat lifecycles. -->
# System notices

`internal/notices` is Falco's system notification service: one table any core
feature or plugin adapter can insert rows into, which the agent reaches through
a tool. The service itself is in `internal/notices`; the application wiring,
the hidden-chat rules and the background janitor are in
`internal/app/notices.go`. Notices are machine-generated events, not
conversations: they never appear in search or memory, and their chats stay out
of the chat list while they are quiet (a chat whose run failed or is uncertain
shows up so the owner can see it).

## What a notice is

A notice names its **owner** (a type and id, such as the timer or received
message it belongs to), the **hidden chat** created for it (empty when the
owner already has a conversation of its own), a bounded title and body, a state
(`unseen` or `seen`) and an optional expiry. Features write a notice inside
their own transaction (`InsertTx`), so a state change and its notice commit
together; a restart never leaves one without the other.

## The agent side

- The `notices` tool returns the unseen notices, oldest first, and marks
  exactly those seen in the same transaction. With none unseen it returns
  nothing, so the agent can only ever view what is waiting.
- While any notice is unseen, every model call carries a floating developer
  message: "System Notice: There are n issues pending your review." It
  counts in the context byte budget like other instruction text, goes to the
  chat agent only (never to workers), and disappears once nothing is unseen.
- `notice_decide` records the agent's decision — `action` or `ignore` — on the
  notice's owner object and runs that owner's lifecycle (below). Timer notices
  are decided with `timer_run` and `timer_discard` instead; asking
  `notice_decide` about one is a usage error fed back to the model, not a
  failed mutation.

## Hidden chats

A notice that needs the agent to act gets a **hidden chat**: a conversation
holding only an event (no user turns, no agent reply other than the quiet
`NO_REPLY` sentinel). It exists so the agent has somewhere to think and call
tools. Only a chat that is still hidden may ever be auto-deleted; once the
owner or the agent has written a real turn in it, it is a user chat and every
cascade leaves it alone.

## Lifecycles

- **Timers.** A timer that came due while Falco could not run offers itself for
  review (see [timers](timers.md)): the review note goes into its own
  conversation, or into a new hidden chat when that conversation is gone, and a
  notice row records the pending review. When the timer leaves pending/review —
  run, discarded, cancelled or hard-deleted — the application's terminal hook
  deletes its notices and cascades their hidden chats.
- **Inbound mail.** Each accepted message opens a hidden chat with an event and
  a notice row owned by the message. The agent records its decision on the
  message (`channel_messages.notice_decision`): `action` deletes the notice and
  its hidden chat; `ignore` archives the notice for 24 hours (`expires_at`),
  after which the janitor deletes it and the chat.
- **Janitor.** A 60-second background pass in `internal/app` is the backstop
  for every lifecycle: it deletes expired ignores, notices whose owner row is
  gone (the message or timer was deleted elsewhere), and notices whose timer
  has left pending/review, cascading their hidden chats each time.

## Deletion rules

Notices and hidden chats are deleted only by these cascades and by the owner.
The user hard-deletes what they own (a timer, a chat); the agent and workers
archive only, unless a feature explicitly allows more. A proper logging system
for these events is on the backlog; for now the decision is recorded on the
owner object.
