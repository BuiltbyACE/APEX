# ADR 011: Canonical answer hash v1

Status: Decided (foundation milestone).

## Context

Edge and central must independently compute one comparable hash of a sitting's final answers. Two implementations (Go and TypeScript) and shared test vectors are required so a mismatch is unambiguous evidence of a durability or sync problem.

## Decision

SHA-256 (lowercase hex) over the byte stream specified in `contracts/README.md`:

- ASCII domain `APEX-ANSWERS-V1`
- `u32` big-endian byte length of `sitting_id`, followed by its UTF-8 bytes
- `u32` big-endian question count
- questions sorted by UTF-8 byte order of `question_id`; for each: `u32` length-prefixed `question_id`, `u32` length-prefixed full `value` (UTF-8 bytes), `u64` big-endian `epoch`, `u64` big-endian `seq`

The winning operation for each `question_id` is the committed operation with the greatest `(epoch, seq)`. Quarantined operations are excluded.

## Alternatives

- Hash the operation log (order-sensitive, differs after transfer replays).
- Hash only current values without `epoch`/`seq` (loses provenance of which operation won).
- JSON serialization with sorted keys (ambiguous escaping and integer encoding across languages).

## Consequences

Length prefixes eliminate delimiter collisions; binary big-endian integers and explicit UTF-8 sorting are identical in Go and TypeScript. Five shared vectors in `contracts/fixtures/v1/answer-hash.json` are executed by both test suites. Any change requires a new versioned domain string, not an edit to v1.
