# Deleting a chat

Deleting a chat removes the chat and everything made in it. One function
(`deleteRows` in `internal/orchestrator/manage.go`) does it in a single
transaction per chat, so it can safely run again if it was cut short.

## Several chats at once

Deleting chats from the sidebar — one or many — starts a background job
(`internal/deletion`). The
chats to delete are stored first, then removed one by one; a crash or restart
resumes the job where it stopped. Chats waiting to be removed are hidden from
the list. The sidebar shows a progress bar with Cancel; chats already removed
stay removed. A chat that cannot be deleted (for example a worker that will not
stop) is marked failed, and the rest carry on.

API: `POST /api/conversations/bulk/delete` (answers 202 with the job),
`GET /api/deletions`, `GET /api/deletions/{id}`, `POST /api/deletions/{id}/cancel`.
Finished jobs are forgotten a day after the job was created. Deleting the open
chat from the chat screen's own Delete button or menu is immediate.

**Removed**
- Messages, run state, pending messages, thoughts, cards, files uploaded to
  the chat (and their extracted text), the "seen" marker, notifications, autopilot
  settings, usage rows and the chat's context summaries.
- Every worker the chat started: its events, call logs, results (and their search
  text and vectors), artifacts, summaries, cards and usage rows.
- Queued or running workers are stopped first. If one does not stop in time the
  delete answers "busy" and nothing is removed.

Back Office pruning and the Mailbox Trash cascade use the same cleanup but
never stop workers or runs. They check eligibility inside the deletion
transaction and leave busy chats alone.

**Kept, but unlinked from the chat**
- Records with their own home outside the chat: sent or received messages,
  contact changes and timers — reminders and plugin timers alike. They keep
  their data, lose their chat link and are managed from there; a timer keeps its
  schedule and its text, and a fire after the deletion still opens a fresh Back
  Office chat (see [timers](timers.md)). Pending scheduled-send outcome
  handoffs survive deletion independently of the source chat.

## Leaving no trace in the file

The database zeroes deleted content as it goes (`secure_delete`), and after a
deletion job the file is compacted (`VACUUM`), so removed text does not stay in
free pages. Compacting blocks other writes and can take time on a large database.
The same compaction follows a message deleted forever from the Mailbox Trash
(see [channels](channels.md)).

## Data from chats deleted by older versions

Older versions removed only the chat row, leaving its background tasks,
context summaries, thoughts, markers, reminders and plugin-record links
behind. Those tasks lost their chat link, so the task list shows them as
finished tasks belonging to no chat ("Untitled chat"). A task made without any
chat looks the same, which is why clean-up is a button you press, not
automatic.

Clean-up deletes thoughts and conversation summaries; records that survive a
chat — timers and plugin-owned records (sent mail, contact changes) — stay,
unlinked, just as in a normal delete. Deletion-job rows are not counted as
leftovers and expire on their own.

**Settings → Advanced → Data from deleted chats** shows how many leftover
items remain (finished tasks that belong to no chat, plus deleted chats that
still have data) and removes them with the same job and progress as a normal
delete (`GET`/`POST /api/deletions/leftover`). Nothing is removed without
asking. If checking the job's progress fails, the page keeps the job and offers
Retry instead of reporting success.

**Not covered**
- Memories the agent saved keep a short text reference like `chat 1a2b3c4d`; they
  are user data, managed on the memory page.
- Backups and copies of the database file that you made yourself.
- The finished job list keeps the chat ids and a short failure reason, and is
  forgotten a day after the job was created.

`TestDeleteChatLeavesNothing` (`internal/app`) scans the whole database for the
deleted chat's ids and text, so a new table that stores chat data must be added
to `deleteRows` or that test fails.
