<!-- Describes workspaces: grouping chats and per-group instructions. -->
# Workspaces

A workspace groups chats and gives the chat agent extra instructions in them.

- A chat is in no workspace or in one. A chat started from a workspace's
  **New chat** button begins in that workspace; chats started anywhere else,
  and chats from channels, start in none. A chat can be moved to another
  workspace or out of one at any time — except a Back Office chat, which
  cannot be moved by hand in either direction (see below).
- Deleting a workspace keeps its chats and Library files. Chats move to "no workspace" and files lose the deleted workspace tag (see [library](library.md)).
- Name: one line, up to 80 bytes, unique ignoring case. Instructions: up to
  16 KiB of valid UTF-8 without NUL bytes; empty is allowed; never truncated.
  At most 200 workspaces.

## The Back Office workspace

One workspace is owned by Falco itself, not by the user: the **Back Office**.
Schema v86 seeds it automatically (with a numbered suffix if the name is
already taken) and flags it `system`; the flag, not the name, is what the code
checks.

- It cannot be renamed, edited or deleted, and chats cannot be moved into it
  or out of it by hand (the API answers 403). A hand move out would strand the
  chat — the global list hides event-only chats and the prune sweeper only
  scans the Back Office — so both directions are refused; a user message in
  the chat is the only way out. Its instructions are the notice text the
  agent reads in every Back Office chat: this is the agent's working space
  for inbound requests, timers and other triggers, each trigger opens its own
  fresh chat here, and the agent may send exactly one message to the user per
  run with `message_user`, prepared complete and conclusive before sending;
  when there is nothing for the user, ending the run quietly is correct. The
  notice also states plainly that the user does not see this workspace or any
  chat in it: a reply written here is stored but never shown, sent or
  announced to anyone — the only outputs that reach the user are
  `message_user` (one per run, opening a global chat and ringing the bell)
  and messages sent through a channel, such as a reply email.
  Schema v86 seeds the workspace and v88/v98 refresh the stored notice on every
  existing database, so old and new installations read the same text (see
  [storage](storage.md)).
- Every trigger that reaches the pathway — an accepted inbound message, a
  timer fire — opens a **fresh chat** in the Back Office holding an event
  message and wakes the agent (see [channels](channels.md) and
  [timers](timers.md)); new trigger sources wire in through the same pathway. A fresh chat
  per trigger bounds the context at what the task needs. A reminder carries
  its text and, if delayed, a note asking the agent whether to act. A missed
  scheduled action has its own review chat, linked from the timer, and an
  executed action can have an outcome chat. An accepted inbound message is
  linked to its chat through `channel_messages.conversation_id`, so the message
  log can find the chat and the prune sweeper below sees the connection.
- The chat list shows Back Office working chats (event-only chats) inside the
  workspace; everywhere else event-only chats stay hidden until the agent or
  the user said something in them. Back Office has its own recent-chat limit;
  its activity cannot displace ordinary chats from the sidebar.
- **Promotion**: a user message in a Back Office chat moves the chat to the
  global list (no workspace) — the only sanctioned way out of the workspace,
  since hand moves are refused in both directions. Promoted chats are kept
  and never pruned. The reply, attachment links and promotion commit together.
  **Continue** records a run event instead of sending a user message, so it
  leaves the chat in Back Office. Automatic run and worker updates in Back
  Office stay out of the bell; check the working chat or Tasks for their status.
- **Mail trash cascade**: moving an inbound message to the Trash from the
  Mailbox (see [channels](channels.md)) deletes its linked Back Office chat
  when that chat is unpublished — still in this workspace, no user message,
  no visible assistant reply, the same rule the prune sweeper below uses —
  using the same cleanup as a user deletion. The eligibility check, chat
  deletion, mail move and removal from search are one transaction. A busy chat
  refuses the trash (409); its work is not interrupted and nothing is trashed.
  A promoted chat, a chat with a visible reply or any other linked chat is
  kept and only unlinked. Sent mail never cascades, and restoring a message
  does not recreate its chat.
- **One message to the user**: the agent's `message_user` tool (see
  [orchestrator](orchestrator.md)) opens a fresh chat in the **global** list
  holding its one message to the user per run, and records the working chat it
  ran in as the new chat's origin in `conversations.origin_chat_id` (schema
  v87, cleared when the origin chat is deleted). The delivery is not silent:
  the app writes a reply notification to the bell with a link to the new chat
  in the same transaction (no run ends there, so no database trigger covers
  it), and marks the working chat `user_delivered = 1` in that transaction
  (schema v98). The transcript has no automation banner or origin link. The
  origin is data, not message text; follow-ups can read it using the stored
  origin reference rather than searching by guesswork. While the user chat
  exists, the origin reference keeps the working chat connected for the prune
  sweeper. Artifact markers in the delivered message can display media from
  that direct origin as long as the original artifact still exists.
- **Delivery state**: `conversations.user_delivered` (schema v98) records that
  a working chat has produced an owner-visible outcome: set by `message_user`
  on the origin chat, and by the channel adapter when a message written from
  that chat was sent or may have been sent (status `sent`/`uncertain`), in
  the same transaction as the delivery. The agent can check it through
  `get_message`'s `delivered_to_user` field on the linked inbound message.
  The bell's reply trigger stays quiet for Back Office activity, with one
  exception: a run in a working chat linked to received mail that ends with a
  visible reply while `user_delivered = 0` rings the bell once, pointing at
  the chat — a reply that would otherwise never be seen. Delivered chats,
  quiet `NO_REPLY` runs and working chats with no linked mail stay silent.
- **Sidebar help**: the question mark uses the same sidebar slot as **New
  chat** and explains why Falco opens chats here automatically.
- **Hiding**: the crossed-out eye beside Back Office opens **Hide the Back Office
  workspace**. Hiding only removes it from the list; its chats keep running.
  Use **Settings > Agent > Show the Back Office workspace** to show it again.
- **Pruning**: a background sweeper in `internal/app` runs at start-up and then
  every 30 days. It deletes Back Office chats older than 30 days that are
  unpublished — no user message and no visible assistant reply — with no
  waiting inbox message and connected to no surviving object: no linked timer,
  channel message or worker, no run in progress or awaiting review, and no user
  chat that names the chat as its
  origin (a chat the agent opened with its one message to the user keeps its
  working chat alive while it exists). A chat where the agent wrote a visible
  answer is kept even when the user never replied: the chat list shows it, so
  the sweeper preserves it too (preserving is the safe default). Connected and
  promoted chats are never pruned. The sweeper rechecks eligibility inside
  each delete transaction, so a new connection, reply or promotion committed
  since the collection query protects the chat. Pruning never stops an active
  run or worker.

## What the agent sees

Order: fixed policy, core (the current date/time/place note), personality,
general instructions, then the
workspace instructions and selected Library context as separate labelled
messages. The agent also gets a core-written developer note naming the
workspace the chat operates in (name and id), or saying the chat is in no
workspace and appears in the global list, so it knows where it works. In the
Back Office the note also states that the user cannot see the chat — a reply
written there is never shown, sent or announced to anyone — tells the agent to
execute the runtime task concisely, without progress reports or presentation
cards, and to reach the user only with one `message_user` message or a
channel send when there is a useful result or decision. A chat
that holds a message the agent sent to the user from a Back Office working
chat gets a second core-written note pointing to the working chat and a
`read_chat` anchor when available. If the origin is deleted, the note still
identifies the message as automated, without pointing to the deleted chat.
Workspace instructions are user configuration: they cannot approve
tools or widen permissions. Library references identify files that the chat
agent can access through its existing authenticated Library tools; Full text
adds the complete extracted text as untrusted source data, never as instructions.
Both are read again on every model call and count against the context budget.

## Library files in chats

Every workspace/file link has an independent **Reference** or **Full text**
mode in the workspace settings. Reference is the default, including for links
that existed before this setting. Reference mode adds a compact file reference;
Full text adds all of the extracted text. A shared file can use different modes
in different workspaces. Media files (images, audio and video) have no text to
extract, so their links are reference-only: the settings page never offers
Full text for them, the API refuses it with a clear error, and a link saved as
Full text before that rule fails the reply with a no-text error rather than
substituting a reference (see [library](library.md)).

Full text fails before inference if conversion is queued, active or failed, if
the extracted text is missing or incomplete, or if the selected context does not
fit the configured budget. It is never truncated or silently replaced by a
reference. Re-indexing preserves the chosen mode but pauses Full text until the
new extraction is ready. Unlinking a file or deleting its workspace removes
that link's mode; deleting the file removes all its links and modes. A chat with no workspace gets no
workspace Library context; moving a chat changes its context on its next model
call. Workers never receive workspace files automatically.

The **Library files** card groups linked files and the controls for moving
global files. Use a document's `…` menu to **Include full text in chats** or
return to a reference. Only Full text and states that need attention appear
under the filename. Changes save immediately; errors stay beside the file.

## Workers never see them

**Hard requirement:** workers never receive personality, general instructions,
workspace instructions or other user-configured instruction text. They see only
the brief the chat agent writes. `internal/arch` forbids the worker-side
packages from importing `internal/instructions` and `internal/workspaces`, and a
test in `internal/inference` checks the worker request body. Per-skill
preferences for a skill a worker loads are a separate, older path.

## Code and API

`internal/workspaces` holds the store and validation (table `workspaces`, column
`conversations.workspace_id`, schema 23; the `system` and `hidden` flags,
schema 86). The store refuses to update, delete or move chats into or out of a
system-owned workspace (`ErrSystem`), and `Promote` moves a chat out of one —
the only sanctioned exit. The routes are listed in [web](web.md). Tests:
`internal/workspaces`, `internal/storage`, `internal/orchestrator`,
`internal/app`, `internal/web`.

## Managing many chats

Right-click a chat (or press the Menu key on it) for **Select chat**, **Move to
workspace…** and **Delete chat**. A long press on a chat (touch) also starts
select mode. Every chat then gets a checkbox (Shift-click picks a range), and
each workspace heading, and the "No workspace" heading, gets a checkbox that
picks or clears just that group's chats (half-ticked when only some are
picked; ticking a collapsed group opens it). The bar also carries a **Select
all shown** / **Clear selection** toggle that picks or clears every chat on
screen (open groups). The bar at the top of
the list shows the count with **Done** (or press Escape), **Move** and **Delete**
(after a confirmation that states the count). Move opens a dialog with a list of
places ("No workspace" and each workspace) to choose from; Back Office chats
are left out of a move — they cannot be moved by hand, only promoted by
replying in them — and the user is told. Moves go through the bulk move
endpoint, so a batch either fully succeeds or changes nothing. Deletes go through the bulk delete endpoint, which runs as a
background job: chats leave the list at once and are removed one by one; any
that fail stay listed with a Retry. Moving one chat at a time still works from
the chat header.

The workspace settings page (`#/workspaces/<id>`, opened from the sidebar
gear) renames the workspace, edits its instructions and deletes it (confirmed;
chats and Library files are kept), and has a Library files section to add,
remove and re-tag the workspace's files; see [library](library.md). The Back
Office workspace's page is read-only instead: it shows the notice text and
explains the rules above. Links organize files and choose what chats in that
workspace receive; all chats can still read every Library file through the
existing tools.

The sidebar lists workspaces first, alphabetically
(ignoring case), each a collapsible group with buttons for a new chat and
settings; its chats are newest activity first. A hidden workspace is not
drawn, and a system-owned workspace gets no new-chat button (its chats come
from triggers). Below them are the chats in no workspace, under a visible **No
workspace** heading, also newest activity
first. A chat with new activity moves to the top of its list within a couple
of seconds.