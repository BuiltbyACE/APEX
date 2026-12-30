# Milestone report — External Validation Gate (2026-12-28)

> **Addendum (2026-12-29):** this report is the historical snapshot at `dad5283` / `f729dd6` (32 contract cases). Since then, Wave 1 (`S-01`–`S-08` of `docs/engineering-plan.md`) has been implemented and verified at **synthetic/simulated scope** in the working tree (uncommitted): contract cases are now **38** (all 32 original names retained + 6 `transfer-response` cases), candidate auth uses `X-Device-Credential`, staff endpoints use named role-checked accounts, and non-dev startup/sync enforce TLS, fail-closed config and per-device HMAC. See `docs/project-checklist.md` and `docs/engineering-plan.md` for current status. **Nothing in Wave 1 changes the external gates below: physically validated and institutionally approved remain NOTHING / OPEN (real SEB, Q1 power cut, 12 Mnara §27 items and 10 privacy items all still OPEN).**

Scope: §23 foundation only. No pilot features, no real student data, no production Mnara connection. Statuses below are kept strictly separate; documentation or a passing simulation never closes an external gate.

## Status ledger

| Category | What is in it |
|---|---|
| **Implemented** | §23 foundation: shared v1 JSON Schemas + 32 cross-language contract cases + 5 canonical answer hash vectors; Go edge and stub central with SQLite `WAL`/`synchronous=FULL`, monotonic `seq`, token epoch rotation, verbatim unknown-version quarantine, transactional outbox (single-session batches), per-item-isolated central sync with payload-derived dedup keys and `sync_id` identity checks, Config Key verification (header + SEB JS API), idempotent per-sitting submit, `OperatorClose` unsubmitted-sitting/pending-outbox/hash gate with session sealing before deletion; TypeScript candidate journal with commit-before-ack, persisted submission state/receipt/stable `submission_id` and `fsync` file storage, `EdgeClient` sending `X-SafeExamBrowser-ConfigKeyHash`; `/seb-check` + `seb-probe.js` dual-backend (`localStorage` and IndexedDB `durability: 'strict'`) survival probe; automated failure harness; send-ready Mnara §27 email and privacy/consent review drafts. |
| **Automatically tested** | `go build ./...` + `go vet ./...` + `go test ./... -count=1` pass (`internal/contracts` 32 cases + 5 hash vectors; `tests` full harness, including G3 and G9 at 20 repetitions each, G1/G2/G4/G5/G7/G8/G10, extra assertions and 7 foundation regression tests). `npm test` pass (5 files, 28 tests: shared contracts/hash, journal, `fsync` survival, browser probe, 5 TS regression tests); `npm run typecheck` pass; `npm audit` = 0 vulnerabilities. All harness "power cuts" and restarts are **simulations** (`docs/testing/failure-harness.md`). |
| **Physically validated** | **Nothing.** No official SEB installation, no trusted CA/certs, no hardware power cut, no school network or edge machine tested. Partial real-Chromium checks (clean close + forced kill of Chrome processes at 0.25–0.8 s, no SEB, no power cut) are recorded in `docs/testing/chromium-partial-check.md` and explicitly do not prove Q1. |
| **Institutionally approved** | **Nothing.** Confirmed Mnara facts (ADR 013: Year 10/11 non-graded mock, supervised lab, standalone APEX, ownership split, mock isolation, Kenya / Data Protection Act 2019 context, SafariStack Django/DRF + Angular + PostgreSQL Mnara system) are decisions recorded from the owner, **not** institutional approval. All 10 rows of `docs/privacy/checklist.md` remain OPEN; drafts are not sent or approved. |
| **Deferred** | Full pilot features (authoring, sittings, dashboard, results); G6 camera-unplug alert, G11 result export / production refusal, G12 monitoring-service disabled; frame contracts and Python camera prototype; remote-home functionality; live graded examination. |

## Completed in this milestone

- Foundation commits and GitHub merge pushed to `origin/main`; dev-only `vitest` upgraded to `^5.1.2` in a separate commit (`5ac4707`) and npm audit cleared.
- Real-browser bug fixes (`0826b70`): IndexedDB store creation moved to `onupgradeneeded`, and check-page buttons gated until the probe module attaches handlers.
- Mnara decisions separated from unknowns (`6b44caf`, `06e0ef3`): ADR 013, `docs/outreach/mnara-survey.md` tracker with all 12 unknowns **OPEN**, and clean `docs/outreach/mnara-survey-email.txt` requesting all 12 answers in one reply.
- Privacy/consent review preparation: `docs/privacy/review-pack.md` (10 reviewer questions + blank sign-off fields), linked from `docs/privacy/checklist.md` and `docs/privacy/consent-process.md`; wording made conditional on OPEN SEB installation permission and camera availability.
- Foundation durability/sync review fixes (path A under External Validation Gate; minimal production-path changes, each proven by failing-then-passing regression tests: `backend/tests/regression_test.go` (7 Go tests) and `apps/candidate-web/test/regression.test.ts` (5 TS tests)):
  - Submit idempotent by `sitting_id` across restarts and `submission_id` changes; cross-sitting `submission_id` reuse → HTTP 409 `CONFLICT` (no UNIQUE 500). Journal persists `submitted`, confirmed/adopted `receipt` and one stable `submission_id`; `resume` adopts server receipts (e.g. `Finalize`) without replaying; `SAVED` restored after reload/resume when nothing is pending.
  - `ack_seq`/`highest_committed_seq`/`final_seq` cursors admit `0` via `$defs/seqOrZero` (operation `seq` stays ≥ 1); zero-cursor acks/sync states and blank `Finalize` (`final_seq: 0`) are schema-valid and sync to central.
  - `event-batch` uses `eventBatchItem` so unknown `schema_version` events quarantine **verbatim** (`unknown_schema_version`) with v1 siblings accepted; standalone `event-envelope` stays `const: 1`.
  - Edge `Sender` sends one `exam_session_id` per batch and requires exact ack coverage of sent items. Central isolates per-item conflicts (`invalid_payload`, `content_conflict`, `unknown_schema_version`) into schema-valid `quarantine-record` rows without aborting siblings, derives canonical dedup keys from validated payloads, and rejects mismatched `sync_id` reuse with HTTP 409 without altering the cached ack.
  - `OperatorClose` blocks on unsubmitted sittings (`unsubmitted_sittings`, HTTP 409) as well as pending outbox and hash mismatches, is idempotent, seals closed sessions (`SESSION_CLOSED`, HTTP 409), and `PurgeClosedSession` requires closure.
  - `EdgeClient` sends lowercase hex `SHA-256(request URL without fragment + configKey)` in `X-SafeExamBrowser-ConfigKeyHash` and never sends raw `X-SEB-Config-Key`.

## Remaining blockers (external, cannot be closed by code)

1. **Q1 hardware power-loss + real SEB check** — `docs/testing/seb-early-check.md` §7: on a Windows laptop with official SEB and trusted CA, run ≥6 consecutive hard power-offs at the shortest delay plus 3 at ~2 s and 3 at ~5 s, recording exact both-backend survival and write→interruption delay per trial. No physical reliability or SEB compatibility is claimed before this passes.
2. **§27 Mnara answers** — all 12 unknown items OPEN (`docs/outreach/mnara-survey.md`); email not sent from this workspace (no contact address/channel configured).
3. **Privacy and legal sign-off** — `docs/privacy/checklist.md` items 1–10 OPEN; blocks real student data and the volunteer dry run.
4. **Staging / institutional permission** — no dedicated Mnara staging environment, approved integration interface, SEB/CA install permission, named invigilators or DPO confirmed.

## Test evidence (latest full run, 2026-12-28)

- `backend`: `go build ./...` pass; `go vet ./...` pass; `go test ./... -count=1` pass (`internal/contracts` 32 cases + 5 hash vectors, `tests` full harness with G3 and G9 = 20 repetitions each plus 7 regression tests).
- `apps/candidate-web`: Vitest 5.1.2, 5 files / 28 tests pass; `tsc --noEmit` pass; `npm audit` = 0 vulnerabilities.
- `docs/testing/failure-harness.md` lists exact gate coverage and run counts; `docs/testing/chromium-partial-check.md` records the partial non-SEB browser probe and its limitations.

## Next authorized engineering task

**No new product features** until the external validation gates above are reviewed. Authorized work is limited to keeping the automated regression suites green and maintaining the review-ready privacy/consent and validation-evidence templates without hardware assumptions. The first external-validation task, once a provisioned SEB laptop and Mnara contact are available, is to execute `docs/testing/seb-early-check.md` §7 and send `docs/outreach/mnara-survey-email.txt` — both owned by external parties, not closable by documentation.
