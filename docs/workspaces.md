<!-- Describes workspaces: grouping chats and per-group instructions. -->
# Workspaces

A workspace groups chats and gives the chat agent extra instructions in them.

- A chat is in no workspace or in one. A chat started from a workspace's
  **New chat** button begins in that workspace; chats started anywhere else,
  and chats from channels, start in none. A chat can be moved to another
  workspace or out of one at any time.
- Deleting a workspace keeps its chats and Library files. Chats move to "no workspace" and files lose the deleted workspace tag (see [library](library.md)).
- Name: one line, up to 80 bytes, unique ignoring case. Instructions: up to
  16 KiB of valid UTF-8 without NUL bytes; empty is allowed; never truncated.
  At most 200 workspaces.

## What the agent sees

Order: fixed policy, core (the current date/time/place note), personality,
general instructions, then the
workspace instructions and selected Library context as separate labelled
messages. Workspace instructions are user configuration: they cannot approve
tools or widen permissions. Library references identify files that the chat
agent can access through its existing authenticated Library tools; Full text
adds the complete extracted text as untrusted source data, never as instructions.
Both are read again on every model call and count against the context budget.

## Library files in chats

Every workspace/file link has an independent **Reference** or **Full text**
mode in the workspace settings. Reference is the default, including for links
that existed before this setting. Reference mode adds a compact file reference;
Full text adds all of the extracted text. A shared file can use different modes
in different workspaces.

Full text fails before inference if conversion is queued, active or failed, if
the extracted text is missing or incomplete, or if the selected context does not
fit the configured budget. It is never truncated or silently replaced by a
reference. Re-indexing preserves the chosen mode but pauses Full text until the
new extraction is ready. Unlinking a file or deleting its workspace removes
that link's mode; deleting the file removes all its links and modes. A chat with no workspace gets no
workspace Library context; moving a chat changes its context on its next model
call. Workers never receive workspace files automatically.

The Library files section explains both modes and provides a labelled,
keyboard-operable choice for each linked file. A successful change is saved
immediately; failures stay visible beside the choice.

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
[web](web.md). Tests: `internal/workspaces`, `internal/storage`,
`internal/orchestrator`, `internal/app`.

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
places ("No workspace" and each workspace) to choose from.
Moves go through the bulk move endpoint, so a batch either fully succeeds or
changes nothing. Deletes go through the bulk delete endpoint, which runs as a
background job: chats leave the list at once and are removed one by one; any
that fail stay listed with a Retry. Moving one chat at a time still works from
the chat header.

The workspace settings page (`#/workspaces/<id>`, opened from the sidebar
gear) renames the workspace, edits its instructions and deletes it (confirmed;
chats and Library files are kept), and has a Library files section to add,
remove and re-tag the workspace's files; see [library](library.md).
Links organize files and choose what chats in that workspace receive; all
chats can still read every Library file through the existing tools.

The sidebar lists workspaces first, alphabetically
(ignoring case), each a collapsible group with buttons for a new chat and
settings; its chats are newest activity first. Below them are the chats in no
workspace, under a visible **No workspace** heading, also newest activity
first. A chat with new activity moves to the top of its list within a couple
of seconds.