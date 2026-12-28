# Attachments

Users can attach images and PDFs to a chat message (paperclip, drag and drop). Files belong to one conversation and are deleted with it.

## Rules

- At most 8 files per message and 20 MiB per file. The file type is decided by its bytes, never its name or declared type.
- New image and PDF uploads retain their original bytes. Images (PNG, JPEG, GIF, WebP) are decoded with a 30 megapixel cap; a separate model copy of a large image is shrunk and re-encoded to at most 200 KiB.
- PDFs are turned into text (`ledongthuc/pdf`) with limits: 500 pages, 2 MiB of text, 30 seconds, and panics are caught. Scanned PDFs with no text are refused. The text is stored as a result (`pdf_text`) with a `--- page N ---` marker before each page that has text.
- PDF metadata, result and searchable text are saved together in one database transaction. Removing an unsent PDF also removes its result and text in one transaction.
- Names are cleaned of paths and control characters.

## Flow

1. Endpoints (all behind the session gate):
   - `POST /api/conversations/{id}/attachments?name=` (raw body) stores a file
     and returns its ID; `DELETE .../attachments/{aid}` removes an unsent file.
   - `GET /api/attachments/{id}` previews the model image;
     `GET /api/attachments/{id}/content` downloads the retained original
     (`?view=1` previews PDFs).
   - Reads send `nosniff`, a restrictive CSP and no-store caching; downloads
     are forced to binary.
2. The message post lists `attachments: [ids]`. The inbox text gets a note naming each file and its `attachment_id` (and, for PDFs, the `read_result` result ID). The note is labeled as data from the user, not instructions. The web UI hides it and shows chips instead.
3. The main agent reads PDFs with `read_result`. It sees pictures only when its model reads images and the plugin declares `vision`; unknown models get none. Only the newest picture message is shown (at most 2 images, 400 KiB); older pictures stay reachable by ID.
4. To use a file in a worker, the agent passes the IDs in `spawn` `attachments`. The system adds a file note to the worker's instructions, lets it `read_result` the PDF text, and sends pictures with the goal. `spawn` refuses pictures for profiles without `image` input and PDFs for one-shot profiles (presets that make a single tool-less model call).

## Limits to know

- PDF text is stored as a normal result, so `search` (area `attachments`) can find it from any conversation.
- Older PDFs have no retained original; older image bytes may be processed copies and can be downloaded only under a `processed-` file-name label. A missing original returns 410, while a deleted or unknown attachment returns 404. Extracted PDF text and original bytes are separate.
- Rewinding a chat does not remove files; deleting the conversation does.
- A sent file whose original is retained carries a **Save to Library** control on its chip (`POST /api/attachments/{id}/library`). It saves the original to the [Library](library.md) as the user's file. If the bytes already exist, it reuses that file and keeps its workspace links and context modes. Attachments are not saved to the Library automatically and are removed with the chat.

`internal/fileaccess` resolves source-qualified `library`, `attachment` and
`artifact` IDs to original bytes and a SHA-256 digest. It does not accept paths
or substitute a historical processed image when the original is unavailable.

Files meant to be kept and searched across chats belong in the [Library](library.md), not in attachments.
