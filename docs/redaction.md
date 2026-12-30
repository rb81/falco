# Redaction

`internal/redact` replaces explicitly supplied secret values in text. It is
connected to the [worker runner](runner.md) only by explicit trusted constructor
opt-in. Other callers must redact before sending text to storage or display and
must handle errors without using the original text as a fallback.

Create a redactor with `redact.New(secrets)` and call `Redact(text)`. Matching
is exact, case-sensitive, and performed against the original UTF-8 text.
`With(extra...)` returns a redactor that matches the original values plus the
extras, for secrets that exist only for one call — an OAuth access token
refreshed on the way — and therefore are not in the stored snapshot; the same
validation limits apply to the combined list, so a call that cannot redact its
own token fails instead of leaking it.
All matches are covered, including overlaps and repeated occurrences.
Overlapping or adjacent matches form one range, replaced by `[REDACTED]`.
The result does not depend on the order of the values. Duplicate values are
accepted. The result is checked against every supplied value. If a marker or
its surroundings form a match, `Redact` returns an error and no text instead.
An empty list is allowed and leaves valid text unchanged.

An individual secret must be nonempty valid UTF-8 and at most 4,096 bytes.
The list may contain at most 64 values and 65,536 bytes in total, counting
duplicates. Text must be valid UTF-8 and at most 262,144 bytes. Limits are
inclusive. Invalid inputs return an error without including the input, and
`Redact` returns an empty result on error. The package does not log values.
The output can be larger than the input because of replacement markers.
Matching takes linear time per distinct secret, including overlapping matches.

`RedactOutput(text)` uses the same matching and verification rules for worker
output, with a 16 MiB ceiling on both input and expanded output. It matches the
whole input, not independent chunks, so matches crossing storage or small-text
boundaries are covered. It returns no text for invalid UTF-8, oversized input,
oversized expansion, a nil receiver or failed verification. Working memory is
bounded by the input ceiling (a four-byte difference count per input byte), the
output ceiling, and the secret limits (one prefix table per distinct secret, at
most 64 × 4,096 entries). `Redact` retains its existing 256 KiB input contract.

This is not a general secret detector. Unknown, partial, encoded, transformed,
or differently cased values may escape. Do not treat a successful result as
proof that it is safe to disclose. Values and text remain in process memory;
secure erasure is not provided.
