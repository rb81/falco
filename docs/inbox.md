# Message inbox

The internal inbox stores user messages for conversations and guidance for
workers using the same ordered queue. It does not run an orchestrator, connect
a model or provide a user interface.

Create a conversation before sending it messages. Each message contains
non-blank UTF-8 text of at most 8,192 bytes. Each recipient can have at most
1,000 pending messages. Pages contain at most 100 messages and use the last
message ID as a cursor. History includes both delivered and pending messages.

Read pending messages in order and acknowledge them in order after applying
them. Acknowledgement does not delete history. Conversation consumers must
ensure there is only one active consumer per conversation: the inbox does not
claim messages or prevent duplicate processing. A crash between applying and
acknowledging a message can cause delivery again. The future model loop must
coordinate its durable response and acknowledgement; exactly-once processing
is not provided.

Worker guidance can be sent while a worker is queued or running and
acknowledged only while it is running. Existing guidance and its delivery
state are preserved during the database migration.

Messages are stored as plain text, without authentication, access control,
secret redaction or message search. Do not store credentials in the inbox.
