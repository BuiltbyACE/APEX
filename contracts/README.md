# Apex contracts

Versioned JSON Schema (draft 2020-12) files under `schemas/v1/` are the single
source of truth for wire messages in the durability core. `definitions.schema.json`
holds shared definitions; message schemas reference it by `$id`.

Runtime validation is required for incoming data at the edge and central. Unknown
schema versions are kept and flagged, never silently dropped, subject to the S-03
tenant/session binding rule below (mismatching tenant/session fields are rejected
before version handling). Shared valid and invalid fixtures live in `fixtures/v1/`
and are executed in both Go (`backend/internal/contracts`) and TypeScript
(`apps/candidate-web`). There are **15** schema files and **40** cases in
`contract-cases.json`: all 32 original case names are preserved (`transfer-response
valid` updated in place to include required `staff_id` and `reason`), plus 6 new
`transfer-response` cases and 2 receipt `revision` cases (38 baseline + 2). The
`receipt` schema has optional `revision >= 1` (`additionalProperties: false` and
`required` unchanged, so older receipts without `revision` stay valid).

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
- `epoch < active_epoch` or a non-active-epoch `X-Device-Credential`: rejected
  and quarantined (`stale_epoch` / `stale_client`), never applied to the answer set.
  Body `client_token` is **not** an authenticator (see next section).

## Authentication, credential transport and tenant binding (Wave 1)

Candidate credentials are **edge-issued device credentials**, not shared sitting
tokens:

- **`POST /api/v1/sittings/authenticate`** (SEB Config Key required when configured;
  edge-local DB lookup only — zero central calls): body is strict JSON
  `{"sitting_code": "..."}` (unknown fields -> HTTP 400). On success HTTP 200
  returns **exactly six keys**: `sitting_id`, `exam_session_id`,
  `device_credential`, `epoch`, `highest_committed_seq`, `state`. There is no
  `authenticate-response` schema file; 15 schema files exist and `AuthenticateResponse`
  is serialized from its Go struct. `device_credential` is a fresh UUID issued once
  for `(sitting_id, active_epoch)`; edge stores only its SHA-256 hash in
  `device_credentials`. Unknown code -> 404 `NOT_FOUND`; code past `deadline_at`
  (edge `Now()` clock only) -> 403 `FORBIDDEN`; terminal sitting state -> 409
  `CONFLICT`; code replay / second device while a non-revoked credential exists for
  `active_epoch` -> **403 `TRANSFER_REQUIRED` with no credential**. None of these
  error responses contain a credential or answers.
- **`X-Device-Credential` header is the only credential transport** on candidate
  routes (`GET /sittings/{id}`, `POST /sittings/{id}/answers`,
  `POST /sittings/{id}/submit`, `POST /sittings/{id}/events`), checked in addition to
  SEB Config Key. Body `client_token` fields stay **required UUIDs** in v1 schemas
  for wire compatibility but are never used for auth; `strings.EqualFold` and query
  parameters are never used for credential checks. On the TypeScript side,
  `DurableJournal` stores `device_credential` in `snapshot.client_token` (and writes
  it into outgoing `client_token` fields for schema compatibility) and `EdgeClient`
  sends `X-Device-Credential` (`syncState(sittingID, credential)` requires it;
  `sendAnswers`/`submit`/`sendEvents` accept an explicit `credential` and default to
  `batch.client_token`/`req.client_token`, which equals `device_credential` for
  `DurableJournal`-built requests). Callers constructing their own batch must pass
  the device credential explicitly — a random body `client_token` never
  authenticates.

  | Endpoint | Missing / unknown / wrong-sitting credential | Known revoked or old-epoch credential for this sitting |
  |---|---|---|
  | `GET /sittings/{id}` (`SyncState`) | 403 `FORBIDDEN` (no `answers`/`receipt`) | 403 `TRANSFER_REQUIRED` |
  | `POST .../answers` (`IngestAnswers`) | 403 `FORBIDDEN` (0 rows written/quarantined) | Non-terminal: HTTP 200 `AnswerAck` `status="TRANSFER_REQUIRED"` with `stale_epoch`/`stale_client` quarantine conflicts, committed answers unchanged; terminal: `after_deadline` per existing rule |
  | `POST .../submit` (`Submit`) | 403 `FORBIDDEN` | 403 `TRANSFER_REQUIRED` |
  | `POST .../events` (`IngestEvents`) | 403 `FORBIDDEN` (0 rows written/quarantined) | `tokenMatch=false` -> `stale_client` quarantine conflicts, 0 `events` rows inserted |

  With a valid active-epoch credential, `SyncState` returns 200 even for `SUBMITTED`
  or `TIME_EXPIRED` sittings, and `Submit` returns the stored receipt idempotently
  (across edge restarts and changing `submission_id`).
- **`Transfer` and `transfer-response`:** `POST /sittings/{id}/transfer` requires an
  `invigilator` staff credential (`X-Staff-Token` matching a named
  `StaffCredentials` account with `role="invigilator"`, plus `X-Staff-ID` either
  omitted or equal to that account's ID; body `staff_id` must equal the
  authenticated staff ID). `transfer-request` and `transfer-response` both require
  `staff_id` (`minLength: 1`, `maxLength: 128`) and `reason` (`minLength: 1`,
  `maxLength: 500`), and domain/HTTP also reject whitespace-only values (400
  `INVALID_INPUT`). `transfer-response` `client_token` is the **non-secret**
  `transfers.new_client_token` UUID reference (never the device credential). Edge
  HTTP `Transfer` additionally includes optional `device_credential` (the new
  plaintext credential, returned once). The outbox `transfer` item and central sync
  **never** carry `device_credential`, and a domain replay of an already-applied
  `transfer_id` returns `device_credential` omitted (409 `CONFLICT` if
  `sitting_id`/`staff_id`/`reason` differ). Transfer atomically revokes old
  credentials, increments `epoch`, inserts the new epoch's credential hash row and
  leaves `highest_committed_seq` unchanged.
- **Central policy for `transfer` sync items:** although `device_credential` is
  schema-optional on `transfer-response` (for the HTTP response), central
  `applyItem("transfer")` explicitly rejects any sync item that fails
  `transfer-response` validation, omits/blank `staff_id` or `reason`, **or contains
  `device_credential`** -> per-item `invalid_payload` conflict + schema-valid
  quarantine record (`record_type="transfer"`), 0 `transfers` rows, siblings commit.
  `centralQuarantineTx` strips any top-level `device_credential` key from
  `raw_payload`/`raw_key` before inserting quarantine so plaintext credentials never
  persist on central even in quarantine. Old pre-S-07 transfer payloads missing
  `staff_id`/`reason` are likewise rejected `invalid_payload`, never coerced to
  `'stub'`.
- **S-03 event tenant/session binding (whole-batch 400 rule):** in `IngestEvents`
  (edge HTTP and domain), inside the transaction after batch schema, session-closed
  and credential checks:
  1. `event.sitting_id != batch.sitting_id` -> HTTP 400 `INVALID_INPUT`.
  2. `exam_session_id` present and non-empty and `!= sitting.exam_session_id` -> HTTP
     400 `INVALID_INPUT`; same for `institution_id` vs `sitting.institution_id`
     (**any** `schema_version`).
  3. `schema_version == 1` with missing/empty `exam_session_id` or `institution_id`
     -> HTTP 400 `INVALID_INPUT`.

  Any of (1)–(3) rolls back the **entire batch**: **0 new `events` rows, 0 new
  `quarantine` rows, 0 new `outbox` rows** commit, and nothing is inserted into
  `events` or `quarantine`. Only `schema_version != 1` events whose
  `exam_session_id`/`institution_id` are omitted or match the sitting proceed to
  verbatim quarantine with `unknown_schema_version` (HTTP 200, valid v1 siblings
  accepted, still 0 `events` rows for the unknown-version event). Central
  additionally rejects `event_envelope` sync items whose `exam_session_id` differs
  from `sync-batch.exam_session_id` as `invalid_payload`.

## Staff, edge sync signing and transport security (Wave 1)

- **Staff authentication on edge:** `X-Staff-Token` + optional `X-Staff-ID` header
  checked in HTTP (`authenticateStaff`) and again in domain (`StaffAuth`) with
  SHA-256 digests compared via `subtle.ConstantTimeCompare`. Roles: `invigilator`
  (`Transfer`), `operator` (`OperatorClose`, `PurgeClosedSession`), either role for
  `POST /api/v1/edge/sync/now`. `InstitutionID` on a staff account scopes `Transfer`
  and `OperatorClose`/`PurgeClosedSession` to that institution. Shared `StaffToken`
  (`-staff-token`) works **only** when `DevMode == true` and is forbidden in non-dev
  startup. Staff routes do **not** require the SEB candidate header; candidate routes
  do not accept staff tokens. `staff_audit(audit_id, actor, role, action, target,
  reason, created_at)` (no FK) records transfer/close/purge actor, role, action,
  target, reason and time in the same transaction and survives purge.
- **`finalize` has no HTTP route** (404); `OperatorClose` and `PurgeClosedSession`
  are both exposed on edge (`/api/v1/edge/sessions/{id}/close` and `/purge`,
  operator role, `{"reason": "..."}` body).
- **Edge -> central `/api/v1/edge/sync` transport:** `Sender` sends
  `Authorization: Bearer <central-token>`, plus per-device HMAC headers (required
  when central `DevMode=false`):
  - `X-Edge-Device-ID`: device ID (`batch.EdgeDeviceID`).
  - `X-Edge-Timestamp`: `batch.SentAt` from edge `Service.Now()`.
  - `X-Edge-Signature`: `hex(HMAC-SHA256(secret, timestamp + "\n" + deviceID +
    "\n" + hex(SHA256(body))))`, verified with `hmac.Equal`.
  Non-dev central enforces bearer (`AuthToken`), then HMAC timestamp skew
  (`<= 5 min` vs `s.Now()`), active `edge_devices` row (`revoked_at IS NULL`,
  `secret_hash` = SHA-256 of configured secret, checked per request) and in-memory
  `DeviceSecrets`, HMAC signature, `sync-batch` schema, and
  `X-Edge-Device-ID == batch.EdgeDeviceID`. Failures return fixed
  `{"error":"unauthorized"}` (401 for missing headers/bad timestamp/skew/bad MAC,
  403 for bad bearer, unregistered/revoked device, `secret_hash` mismatch or
  header/body device mismatch) or 400 `{"error":"invalid sync batch"}`, with **0 rows
  applied**. `sync_id` replay semantics are unchanged below. `edge_devices` secrets
  are managed via Go methods `ConfigureDeviceSecret` (startup config; preserves
  `revoked_at`), `RegisterDevice` (registers or explicitly re-admits: sets
  `revoked_at = NULL`), and `RevokeDevice` (sets `revoked_at`, removes cached secret),
  or `-edge-devices` JSON at central startup; there are no HTTP device-admin routes.
- **Fail-closed modes:** `DevMode` defaults to `false` on both binaries. Non-dev
  `edge` refuses startup (before creating a DB file) without SEB Config Key, valid
  TLS cert/key, named `invigilator`+`operator` `StaffCredentials` (or with a shared
  `StaffToken`, or with non-HTTPS `CentralURL` / missing `EdgeDeviceSecret` when
  `CentralURL` is set). Non-dev `central` refuses startup without `AuthToken` and
  valid TLS cert/key and serves TLS. `DevMode=true` logs a loud `DEV MODE ENABLED`
  warning. All JSON responses on edge and central carry `Cache-Control: no-store`.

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
  For a sitting not yet submitted, `Submit` requires the active `X-Device-Credential`
  bound to the sitting's active epoch and server consecutive `ack_seq >= final_seq`;
  `Finalize` (domain-only, **no HTTP route**) commits whatever is saved (`final_seq`
  may be `0`) and moves the sitting to `TIME_EXPIRED`.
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
| `transfer` | `transfer:<transfer_id>` | Must pass `transfer-response` with non-blank `staff_id`/`reason` and **no** `device_credential` (else `invalid_payload`, 0 `transfers` rows, `device_credential` stripped from quarantine); replay matching all non-secret fields is accepted idempotently; any changed non-secret field (incl. `staff_id`/`reason`) is `content_conflict`, never an overwrite |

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
  `edge_device_id`, `exam_session_id` and `request_hash` all match the stored batch.
  `request_hash` is the SHA-256 over canonical JSON of `{edge_device_id,
  exam_session_id, items}` (each item's `outbox_id`, `item_type`, `dedup_key`,
  `payload`), so `sent_at` alone changing does not break replay while any item or
  device/session change does. Any mismatch returns HTTP 409 `CONFLICT` with body
  `{"error":"sync_id reused with different edge_device_id or exam_session_id"}` or
  `{"error":"sync_id reused with different items"}` without applying anything or
  altering the cached ack.

Central acknowledges only after its transaction commits. The edge deletes
nothing until central's computed answer hashes match its receipts, every sitting
in the session has a submission, **and** an operator closes the session.
