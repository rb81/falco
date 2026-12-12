# Message inbox

The internal inbox stores user messages for conversations and guidance for
workers using the same ordered queue. It does not connect a model or provide a
user interface.

Create a conversation before sending it messages. Each message contains
non-blank UTF-8 text of at most 8,192 bytes. Each recipient can have at most
1,000 pending messages. Pages contain at most 100 messages and use the last
message ID as a cursor. History includes both delivered and pending messages.

Read pending messages in order and acknowledge them in order after applying
them. Acknowledgement does not delete history. The inbox alone does not claim
messages or prevent duplicate processing. The orchestrator loop uses an
exclusive run record and atomically copies pending conversation messages into
its transcript and acknowledges them. Do not have another consumer acknowledge
that conversation's inbox concurrently. Messages acknowledged before the loop
first uses a conversation remain in inbox history but are not imported.

The loop checks for messages before each model call and atomically checks again
when committing the response. A message committed before that response
invalidates it and is presented on the next call; a message arriving after
the response commit or during a gateway call is delivered at the next
boundary. An in-flight call is not changed. See
[orchestrator operations](orchestrator.md) for recovery and the limits of this
behavior.

Worker guidance can be sent while a worker is queued or running and
acknowledged only while it is running. Existing guidance and its delivery
state are preserved during the database migration.

Messages are stored as plain text, without authentication, access control,
secret redaction or message search. Do not store credentials in the inbox.
