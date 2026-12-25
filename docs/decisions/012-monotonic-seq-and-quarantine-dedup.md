# ADR 012: Monotonic seq across epochs and deduplicated quarantine

Status: Decided (foundation milestone).

## Context

A transfer bumps `epoch` and rotates `client_token`. If `seq` restarted at 1 on transfer, a resumed client could not tell whether `(sitting_id, epoch, seq)` collisions were legitimate replays or conflicting operations, and "highest committed seq" would not be a single sitting-wide resume cursor. Retry storms of rejected operations also risk flooding quarantine with identical records.

## Decision

1. `seq` increases by one per operation for the whole sitting and never resets on epoch bump. The operation key stays `(sitting_id, epoch, seq)`.
2. After restart, the client queries the server for `highest_committed_seq`, replays journal operations above it, and numbers new operations after `max(server highest_committed_seq, local journal max seq) + 1`.
3. Quarantine records are deduplicated by `(sitting_id, reason, record_type, raw_key)` where `raw_key` is the canonical JSON of the rejected payload. A retry reuses the existing `quarantine_id`, so outbox dedup keys remain stable.

## Alternatives

- Per-epoch `seq` with a separate transfer boundary cursor (two cursors, ambiguous resume).
- Append-only quarantine on every retry (storage growth and noisy review queue).

## Consequences

Resume after same-client restart and after transfer uses the same rule, tested in G3, G9 and G10. Event envelopes use `received_at` as server-owned, so event replay dedup ignores it while answer replay dedup compares the full operation. Changing the seq rule would require a new schema version.
