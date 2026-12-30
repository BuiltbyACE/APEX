# ADR 015: Late-arrival review and monotonic order-independent central merge

Status: Decided (Wave 2 design approved pre-code, synthetic/local scope; implementation verification tracked in `docs/engineering-plan.md`).

## Context

L-04 requires a staff review queue over quarantined records with terminal `ACCEPTED`/`REJECTED` decisions, reasons, immutable audit, optional promotion of late `answer_operation` rows into committed answers, and propagation to central. Two hazards arise once quarantine rows and receipts change after their first sync:

1. `PendingOutboxForSession` orders by `(created_at, outbox_id)`. Because `created_at` is `s.Now()` (often constant under an injected test clock or coarse tick), two outbox rows created in different transactions can share `created_at` and be ordered by random UUID `outbox_id`. An older `PENDING_REVIEW` `quarantine_record` or an older receipt revision can therefore arrive at central **after** a newer decision or newer revision.
2. Central `Apply` runs `applyItem` for every item and records `sync_dedup` only as an observability side effect (`ON CONFLICT (item_type, dedup_key) DO NOTHING`), while `SyncAck` reports `Conflicts` per `outbox_id`. Treating an out-of-order stale update as a `content_conflict` would create false `SyncAck` conflicts, spurious L-03 `CONFLICT` health and stuck watermarks.

## Decision

1. **Idempotent quarantine insertion and outbox emission.** `quarantineTx` returns `(contracts.QuarantineRecord, bool, error)` where `bool` is `RowsAffected() > 0` (`ON CONFLICT DO NOTHING` insert; on conflict re-select stored `raw_json` so the stored `quarantine_id` and current `disposition` survive retries). Edge enqueues `quarantine_record` outbox (`dedup_key = "quarantine:" + quarantineID`) **only when `inserted` is true**. Review decisions explicitly enqueue a fresh `quarantine_record` outbox item carrying the updated disposition, leaving older undelivered outbox rows untouched (never rewriting sent/pending payloads).
2. **Domain review API and terminal idempotency** (`domain/review.go`):
   - `DecideQuarantine(ctx, quarantineID string, in ReviewDecisionInput{DecisionID, Decision, Reason}, auth StaffAuth) (ReviewDecisionResult, error)` validates `uuid.Parse(DecisionID)`, `Decision` in `{ACCEPTED, REJECTED}`, trimmed non-blank `Reason` of at most 2000 runes (else 400), then `verifyStaff` (`invigilator` or `operator`).
   - In one transaction: load quarantine (missing -> 404 `CodeNotFound`) -> `getSitting` + `verifyStaff` institution scope (`checkStaffSittingScopeTx`; cross-institution 403 before any idempotency or state disclosure) -> closed session 409 `CodeAlreadyClosed` (`SESSION_CLOSED`) -> `review_decisions` lookup by `decision_id` PK: matching `(quarantine_id, actor_id, decision, reason)` returns stored record with `replayed: true` and 0 writes; any mismatch -> 409. Otherwise if already decided (`quarantine.disposition != 'PENDING_REVIEW'` or `quarantine_id` present in `review_decisions`) -> 409.
   - `ACCEPTED` on `record_type = 'answer_operation'`: parse `RawPayload` to `AnswerOperation` (verifying `op.SittingID == quarantine.SittingID`) and insert `(sitting_id, epoch, seq, question_id, value, client_time, canonical_json, committed_at=now)` **only if `(sitting_id, epoch, seq)` is unoccupied**, else return 409 rolling back the whole transaction (never overwrite a committed operation). Set `promoted_epoch`/`promoted_seq` and enqueue an `answer_operation` outbox item (`dedup_key = answerDedupKey(op)`) so central `answer_ops` and `computeAnswerHashes` converge with edge. If central's slot is independently occupied by different bytes, central `answer_operation` `applyItem` returns `content_conflict` and L-03 surfaces `CONFLICT` honestly.
   - `ACCEPTED` on `event_envelope`, `submission`, `quarantine_record` or `transfer`: updates disposition only — never inserts into `events` or `answer_ops`. `REJECTED` never promotes.
   - Every applied decision updates `quarantine.disposition` and `raw_json` (`raw_payload` and `raw_key` unchanged), inserts `review_decisions` (`decision_id` PK, `quarantine_id` UNIQUE, `role` from scope helper), enqueues `quarantine_record` outbox, calls `refreshSeqs` and `refreshReceiptTx` (if a receipt exists) and writes exactly one `staff_audit` row (`action = 'review_decision'`, `target = quarantine_id`), all in one transaction.
   - `ListReviewQueue` (institution-filtered via `StaffAccount.InstitutionID`, closed-enum filter validation -> 400 on invalid enum values, `limit` default 100 clamped `1..500`, `offset >= 0`, ordered `(quarantined_at, quarantine_id)`, returns `{items, total, limit, offset}`) and `GetQuarantineDetail` (`{item, decisions}`, missing 404, cross-tenant 403) require `invigilator` or `operator`.
3. **Late-arrival receipt refresh in `IngestAnswers`.** Track `insertedNewAnswerQuarantine` in `IngestAnswers` (any newly inserted `quarantine` row with `record_type = 'answer_operation'` and `inserted == true`); before commit, if true and a receipt exists, call `refreshReceiptTx` in the same transaction (`cause = 'late_arrival'`, `actorID = 'system'`, `reason = 'late arrival answer quarantine'`). No `staff_audit` is written for ingest, and sitting `state` is unchanged (a receipted sitting is already `SUBMITTED`).
4. **Central `receipt` `applyItem` merge** (`central/server.go` only):
   - Validate payload via `DecodeJSON("receipt", ...)` (schema rejects explicit `revision < 1` as `invalid_payload`); map omitted Go `0` to `effectiveRevision = 1`. Local dedup key is `"receipt:" + SubmissionID` when `effectiveRevision == 1` else `"receipt:" + SubmissionID + ":" + strconv.FormatInt(effectiveRevision, 10)`.
   - Identity check against an existing `submissions` row requires matching `sitting_id`, `epoch`, `submitted_at` (and keeps the existing `submission_id`-on-another-sitting check); any mismatch returns `"content_conflict"` (preserving `regression_test.go` `conflictReceipt` behavior). Note `final_seq`, `answer_hash` and `status` are mutable across revisions and are **not** identity fields.
   - No existing row: insert `submissions` (storing incoming `final_seq`, `answer_hash`, `status`, `submitted_at`) and insert `submission_revisions` row for `effectiveRevision` (`cause = 'central_sync'`, `actor_id = 'central-sync'`, `reason = ''`, `ON CONFLICT DO NOTHING`); accepted (`""`).
   - Existing row with stored max revision `exRev = COALESCE(MAX(revision), 1)` from `submission_revisions`:
     - `rRev == exRev`: accept (`""`) iff `(final_seq, answer_hash, status)` equals stored `submissions`; else `"content_conflict"`.
     - `rRev > exRev`: update `submissions` (`final_seq`, `answer_hash`, `status`; `submitted_at` unchanged) and insert `submission_revisions` `ON CONFLICT DO NOTHING`; accepted (`""`).
     - `rRev < exRev`: monotonic stale arrival — return accepted (`""`, local dedup key) with **no** update to `submissions` and **no** `submission_revisions` insert, so out-of-order delivery never produces false `SyncAck` conflicts.
5. **Central `quarantine_record` `applyItem` disposition lattice**:
   - Validate via `DecodeJSON("quarantine-record", ...)` and compute `raw_key` from `canonicalBytes(q.RawPayload)` as today. Identity mismatch on `(sitting_id, reason, record_type, raw_key)` returns `"content_conflict"`.
   - On identity match with stored disposition `d` and incoming disposition `q.Disposition`:
     - `d == q.Disposition` -> accepted, 0 updates.
     - `d == "PENDING_REVIEW"` and `q.Disposition` in `{ACCEPTED, REJECTED}` -> `UPDATE quarantine SET disposition = ?, raw_json = ? WHERE quarantine_id = ?` (with `raw_json = string(canonicalBytes(q))`), accepted.
     - `d` in `{ACCEPTED, REJECTED}` and `q.Disposition == "PENDING_REVIEW"` -> accepted, 0 updates (stale snapshot never regresses a terminal decision).
     - otherwise (`ACCEPTED` vs `REJECTED` terminal disagreement) -> `"content_conflict"`.
   - New-row insert branch and `sync_dedup` observability behavior are unchanged; `applyItem` signature `(ctx, tx, item, payload, batchSessionID, now string)` is unchanged.

## Alternatives

- Upserting/overwriting existing undelivered `outbox` payloads on review decision (rejected: mutates items already batched/sent or referenced by prior attempts; append-only decision outbox rows plus monotonic central merge is auditable and race-free).
- Treating stale receipt revision or stale `PENDING_REVIEW` as `content_conflict` (rejected: creates false conflicts and L-03 `CONFLICT` whenever UUID tie-break orders an older row after a newer one sharing `created_at`).
- Overwriting a committed `(sitting_id, epoch, seq)` slot on `ACCEPTED` promotion (rejected: violates "content conflicts never overwrite" durability invariant and ADR 012; conflicts must surface instead).
- Using `receipt.status` `AWAITING_REVIEW` for any pending quarantine row regardless of `record_type` (rejected: non-answer review items must not hold an exam receipt in `AWAITING_REVIEW` once all answer questions are resolved).

## Consequences

Central and edge converge to the same `submissions` tuple and per-item disposition regardless of outbox delivery order when decisions are consistent, and genuinely divergent terminal decisions still surface as `content_conflict` / L-03 `CONFLICT`. `submission_revisions` on central uses `cause = 'central_sync'`/`actor_id = 'central-sync'` for central-applied snapshots rather than attempting to replicate edge-only staff actor internals over the existing `receipt` wire schema (wire schema gains only optional `revision`). Edge `submission_revisions` keeps detailed `cause`/`actor_id`/`reason` locally.
