# Tool-call IDs

`internal/toolcallid` checks the IDs a provider gives to tool calls and makes
local ones for old records that have none. The orchestrator and runner use it
when storing and replaying a transcript.

- **Valid:** an ID is accepted if it is 1 to 256 bytes of valid UTF-8, not only
  white space, with no control characters.
- **Fallback:** `falco-turn-<turn id>` for a conversation turn and
  `falco-worker-call-<n>` for a worker call, so each is unique to its place.
- **Unique fallback:** if a fallback is already used, a suffix `-local-1`,
  `-local-2`, and so on is added until it is free.
- **ErrCollision:** returned by callers when one ID would identify more than one
  call; the transcript is then refused rather than replayed ambiguously.
