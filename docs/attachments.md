# Attachments

Users can attach images and PDFs to a chat message (paperclip, drag and drop). Files belong to one conversation and are deleted with it.

## Rules

- At most 8 files per message and 20 MiB per file. The file type is decided by its bytes, never its name or declared type.
- Images (PNG, JPEG, GIF, WebP) are decoded with a 30 megapixel cap. Large images are shrunk and re-encoded to at most 200 KiB, because providers cap request size (about 1 MB).
- PDFs are turned into text (`ledongthuc/pdf`) with limits: 500 pages, 2 MiB of text, 30 seconds, and panics are caught. Scanned PDFs with no text are refused. The text is stored as a result (`pdf_text`) with one `--- page N ---` marker per page.
- PDF metadata, result and searchable text are saved together in one database transaction. Removing an unsent PDF also removes its result and text in one transaction.
- Names are cleaned of paths and control characters.

## Flow

1. `POST /api/conversations/{id}/attachments?name=` (raw body) stores a file and returns its ID. `DELETE .../attachments/{aid}` removes an unsent file. `GET /api/attachments/{id}` serves a stored image (never PDFs) with `nosniff` and a locked-down CSP.
2. The message post lists `attachments: [ids]`. The inbox text gets a note naming each file and its `attachment_id` (and, for PDFs, the `read_result` result ID). The note is marked as user data. The web UI hides it and shows chips instead.
3. The main agent reads PDFs with `read_result`. It sees pictures only when its model reads images and the plugin declares `vision`; unknown models get none. Only the newest picture message is shown (at most 2 images, 400 KiB); older pictures stay reachable by ID.
4. To use a file in a worker, the agent passes the IDs in `spawn` `attachments`. The system adds a file note to the worker's instructions, lets it `read_result` the PDF text, and sends pictures with the goal. `spawn` refuses pictures for profiles without `image` input and PDFs for one-shot profiles.

## Limits to know

- PDF text is stored as a normal result, so `search` (area `attachments`) can find it from any conversation.
- Rewinding a chat does not remove files; deleting the conversation does.

Files meant to be kept and searched across chats belong in the [Library](library.md), not in attachments.
