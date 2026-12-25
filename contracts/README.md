# Apex contracts

Versioned JSON Schema (draft 2020-12) files under `schemas/v1/` are the single
source of truth for wire messages in the durability core. `definitions.schema.json`
holds shared definitions; message schemas reference it by `$id`.

Runtime validation is required for incoming data at the edge and central. Unknown
schema versions are kept and flagged, never silently dropped. Shared valid and
invalid fixtures live in `fixtures/v1/` and are executed in both Go
(`backend/internal/contracts`) and TypeScript (`apps/candidate-web`).

## Scope of this milestone

Only what the durability core needs: answer operations, batches and
acknowledgements, submit requests and receipts, the event envelope and batches,
sitting sync state, transfer, quarantine records, and edge→central sync.
Frame contracts and the Python camera prototype come later.

## Monotonic sequence numbers

`seq` increases by one for each committed operation in a sitting. It does **not**
restart when `epoch` increases, so a client resuming or transferring can always
number new operations after `max(server highest_committed_seq, local journal max seq)`.
Operation identity is `(sitting_id, epoch, seq)`:

- Same key, identical content: ignored (idempotent).
- Same key, different content: rejected, logged, quarantined; never an overwrite.
- `epoch < active_epoch` or a non-matching `client_token`: rejected and
  quarantined, never applied to the answer set.

## Canonical answer hash (v1)

The receipt's `answer_hash` is SHA-256 over a length-prefixed byte stream. It has
one definition shared by Go and TypeScript and verified with
`fixtures/v1/answer-hash.json`.

1. Take all **committed** (non-quarantined) operations for `sitting_id`.
2. For each `question_id`, keep the single operation with the greatest
   `(epoch, seq)` pair. `value` is the full current answer for that question.
3. Build the byte stream (all integers big-endian; strings UTF-8):

   | Field | Encoding |
   |---|---|
   | Domain separator | literal ASCII `APEX-ANSWERS-V1` (15 bytes, no length prefix) |
   | `sitting_id` | `u32` byte length + bytes |
   | Question count | `u32` |
   | For each question, sorted ascending by UTF-8 bytes of `question_id` | |
   | `question_id` | `u32` byte length + bytes |
   | `value` | `u32` byte length + bytes |
   | `epoch` | `u64` |
   | `seq` | `u64` |

4. `answer_hash` = lowercase hex SHA-256 of that stream.

The hash covers the winning `epoch` and `seq` as well as the answer text, so two
sittings with the same answers reached through different histories have distinct
receipts, while a replayed batch always produces the same receipt.

## Dedup keys for edge→central sync

| Item type | Dedup key | Central conflict rule |
|---|---|---|
| `answer_operation` | `sitting_id + "/" + epoch + "/" + seq` | Same key with different content is a conflict, quarantined, never an overwrite |
| `event_envelope` | `event_id` | Same id with different content (ignoring server-owned `received_at`) is a conflict |
| `receipt` | `submission_id` | Same id with different content is a conflict |
| `quarantine_record` | `quarantine_id` | Same id with different content is a conflict |
| `transfer` | `transfer_id` | Same id with different content is a conflict |

Central acknowledges only after its transaction commits. The edge deletes
nothing until central's computed answer hashes match its receipts **and** an
operator closes the session.
