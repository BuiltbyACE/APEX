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
Operation `seq` is always ≥ 1 (`$defs/seq`).

Cursors and finalization bounds (`ack_seq`, `highest_committed_seq` on acks and sync
state, and `final_seq` on receipts and submit requests) use `$defs/seqOrZero`
(minimum `0`), because these are real domain states:

- A fresh sitting with no committed operations has `ack_seq = 0` and `highest_committed_seq = 0`.
- Committing `seq = 2` before `seq = 1` (gap) leaves consecutive `ack_seq = 0` with status `ACCEPTED`.
- Finalizing a sitting with zero answers (`Finalize`) produces a receipt with `final_seq = 0`.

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

## Submit, event version and sync semantics

- **Submit idempotency is per sitting.** Once a sitting has a stored receipt, any
  repeat `Submit` for that `sitting_id` (same or different `submission_id`, including
  after an edge restart) returns that stored receipt with HTTP 200. A sitting has at
  most one submission row and one `receipt` outbox item. Reusing a `submission_id`
  that belongs to a *different* sitting returns HTTP 409 `CONFLICT`, never a 500.
  For a sitting not yet submitted, `Submit` requires active epoch, matching client
  token and server consecutive `ack_seq >= final_seq`; `Finalize` commits whatever
  is saved at the server deadline (`final_seq` may be `0`) and moves the sitting to
  `TIME_EXPIRED`.
- **Events and unknown `schema_version`.** Standalone `event-envelope` remains
  strict v1 (`schema_version` is `const: 1`). `event-batch.items` uses
  `eventBatchItem`: `schema_version == 1` enforces the full strict `eventEnvelope`;
  any other integer `schema_version >= 1` requires only `event_id`, `sitting_id` and
  `schema_version` so the event reaches quarantine **verbatim** (all unknown fields
  preserved in `raw_payload`, never dropped by decoding into the v1 struct). Edge
  and central quarantine such events with reason `unknown_schema_version` and report
  them in `event-ack.conflicts` / `sync-ack.conflicts` while accepting valid v1
  siblings in the same batch. `received_at` is server-owned and ignored for event
  content comparison on both edge and central.
- **Retention gate and session sealing.** `OperatorClose` succeeds only when every
  sitting in the session has a submission, `pending_outbox == 0`, and central's
  committed answer hashes match every sitting's edge receipt hash. When blocked, it
  returns HTTP 409 with `CloseReport` listing `unsubmitted_sittings`,
  `pending_outbox` and `hash_mismatches`. `OperatorClose` is idempotent (re-closing an
  already closed session returns the original `closed_at` and `confirmed_hashes`).
  A closed session is sealed: `answers`, `submit`, `events`, `transfer` and
  `ProvisionSitting` reject writes with `SESSION_CLOSED` (HTTP 409).
  `PurgeClosedSession` requires both a `session_closures` row and zero unsubmitted
  sittings.

## Dedup keys for edge→central sync

Central never trusts the sender's `dedup_key` for deduplication decisions. It derives
the canonical key from the validated payload; authoritative idempotency and content
comparison live in the domain tables themselves (`sync_dedup` records accepted
canonical keys only, so a quarantined item can never poison dedup for a valid item):

| Item type | Canonical dedup key (derived from payload) | Central conflict rule |
|---|---|---|
| `answer_operation` | `sitting_id + "/" + epoch + "/" + seq` | Same key with different content is `content_conflict`, quarantined, never an overwrite; identical content is accepted idempotently |
| `event_envelope` | `event:<event_id>` | Same `event_id` with different content (ignoring server-owned `received_at`) is `content_conflict`; `schema_version != 1` is `unknown_schema_version` with the raw payload quarantined verbatim |
| `receipt` | `receipt:<submission_id>` | Already-submitted `sitting_id` with a different receipt (or `submission_id` used by another sitting) is `content_conflict`; the identical receipt replay is accepted |
| `quarantine_record` | `quarantine:<quarantine_id>` | Same `quarantine_id` with different content is `content_conflict`; identical content or duplicate raw record is accepted |
| `transfer` | `transfer:<transfer_id>` | Same `transfer_id` with different content is `content_conflict`; identical replay is accepted |

Edge→central `Sender` batches always contain items from a **single**
`exam_session_id` (oldest pending session first). Central `SyncBatch.exam_session_id`
must match `event_envelope.exam_session_id` on event items.

### Per-item isolation and `sync_id` replay on central

- **Per-item isolation:** once a `sync-batch` passes outer schema validation, one
  malformed, conflicting or future-version item never aborts the transaction or
  wedges the sender's outbox. Valid siblings commit in the same transaction;
  conflicted items are quarantined as schema-valid `quarantine-record` rows and
  reported once in `sync-ack.conflicts` with reason:
  - `invalid_payload`: item payload fails its domain schema (or event session does not match the batch session).
  - `content_conflict`: item conflicts with already committed central state.
  - `unknown_schema_version`: unknown event `schema_version`.

  Central quarantine records are validated against `quarantine-record` before insert:
  `record_type` is `answer_operation`, `event_envelope`, `quarantine_record` or
  `transfer` (with `receipt` mapped to `submission`), and `sitting_id` is the payload's
  `sitting_id` when it is a valid UUID, otherwise the nil UUID
  `00000000-0000-0000-0000-000000000000` (never `"<nil>"`). Outgoing `SyncAck` is
  validated against `sync-ack` before commit. Edge `Sender` requires every sent
  `outbox_id` to be covered **exactly once** across `accepted_outbox_ids` and
  `conflicts` (and never references unsent IDs), so acknowledged or quarantined items
  are marked `delivered_at` (never deleted before close).

- **`sync_id` reuse rule:** a repeated `sync_id` returns the cached `SyncAck` only if
  `edge_device_id`, `exam_session_id` and the canonical item set (`outbox_id`,
  `item_type`, `dedup_key`, `payload`) all match the stored batch. Any mismatch
  returns HTTP 409 `CONFLICT` without applying anything or altering the cached ack.

Central acknowledges only after its transaction commits. The edge deletes
nothing until central's computed answer hashes match its receipts, every sitting
in the session has a submission, **and** an operator closes the session.
