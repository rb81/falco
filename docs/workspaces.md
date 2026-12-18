<!-- Describes workspaces: grouping chats and per-group instructions. -->
# Workspaces

A workspace groups chats and gives the chat agent extra instructions in them.

- A chat is in no workspace or in one. New chats, and chats from channels, start
  in none. A chat can be moved to another workspace or out of one at any time.
- Deleting a workspace never deletes chats; they move to "no workspace". If it has Library files that belong only to it, the user must choose to delete them or keep them as global files; files shared with other workspaces just lose this tag (see [library](library.md)).
- Name: one line, up to 80 bytes, unique ignoring case. Instructions: up to
  16 KiB of valid UTF-8 without NUL bytes; empty is allowed; never truncated.
  At most 200 workspaces.

## What the agent sees

Order: fixed policy, core, personality, general instructions, then the
workspace instructions as a separate labelled message. They are user
configuration: they cannot approve tools or widen permissions. They count in
the context budget like other instruction text, and are read again on every
model call.

## Workers never see them

**Hard requirement:** workers never receive personality, general instructions,
workspace instructions or other user-configured instruction text. They see only
the brief the chat agent writes. `internal/arch` forbids the worker-side
packages from importing `internal/instructions` and `internal/workspaces`, and a
test in `internal/inference` checks the worker request body. Per-skill
preferences for a skill a worker loads are a separate, older path.

## Code and API

`internal/workspaces` holds the store and validation (table `workspaces`, column
`conversations.workspace_id`, schema 23). The routes are listed in
[web](web.md). The sidebar lists workspaces first, alphabetically
(ignoring case), each a collapsible group with buttons for a new chat and
settings; its chats are newest activity first. Below them are the chats in no
workspace, also newest activity first, with no visible heading. A chat with new
activity moves to the top of its list within a couple of seconds.
Tests: `internal/workspaces`, `internal/storage`, `internal/orchestrator`,
`internal/app`.

## Managing many chats

Right-click a chat (or press the Menu key on it) for **Select chat**, **Move to
workspace…** and **Delete chat**. A long press on a chat (touch) also starts
select mode. Every chat then gets a checkbox (Shift-click picks a range), and
each workspace heading, and the "No workspace" heading, gets a checkbox that
picks or clears just that group's chats (half-ticked when only some are
picked; ticking a collapsed group opens it). There is no pick-everything
button, so a move or delete always covers what you chose. The bar at the top of
the list shows the count with **Done** (or press Escape), **Move** and **Delete**
(after a confirmation that states the count). Move opens a dialog with a list of
places ("No workspace" and each workspace) to choose from.
Moves and deletes go through the bulk endpoints, so a batch either fully
succeeds or changes nothing. Moving one chat at a time still works from the chat
header.

The workspace settings dialog has a Library files section to add, remove and re-tag the workspace's files; see [library](library.md).
