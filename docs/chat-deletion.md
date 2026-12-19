# Deleting a chat

Deleting a chat removes the chat and everything made in it. One function
(`deleteRows` in `internal/orchestrator/manage.go`) does it in a single
transaction per chat, so it can safely run again if it was cut short.

**Removed**
- Messages, run state, pending messages, thoughts, cards, files uploaded to
  the chat (and their extracted text), the "seen" marker, notifications, autopilot
  settings, usage rows, reminders and the chat's context summaries.
- Every worker the chat started: its events, call logs, results (and their search
  text and vectors), artifacts, summaries, cards and usage rows.
- Queued or running workers are stopped first. If one does not stop in time the
  delete answers "busy" and nothing is removed.

**Kept, but unlinked from the chat**
- Records that plugins own: sent or received messages, contact changes and timers
  set up by a plugin. They lose their chat link and the plugin manages them from there.

**Not covered**
- Memories the agent saved keep a short text reference like `chat 1a2b3c4d`; they
  are user data, managed on the memory page.
- Deleted text can stay in free database pages, or in backups and copies you made,
  until the file is rewritten.

`TestDeleteChatLeavesNothing` (`internal/app`) scans the whole database for the
deleted chat's ids and text, so a new table that stores chat data must be added
to `deleteRows` or that test fails.
