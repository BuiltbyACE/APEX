# APEX construction and development checklist

Purpose: one end-to-end view from the §23 foundation through everything built so far and everything still remaining to reach Pilot 1 and later milestones.

Sources: architecture v0.2 (`docs/architecture/Examination-Platform-Architecture (1).md`, §§3–27), `docs/architecture/foundation.md`, `docs/decisions/011`–`013`, `docs/privacy/checklist.md`, `docs/outreach/mnara-survey.md`, `docs/testing/*`, and direct inspection of `backend/` and `apps/candidate-web` as of `f729dd6` (2026-12-28).

## Legend and rules for marking

- `- [x]` = **Done at the stated scope** (code/schema/doc exists and its automated checks pass). It never implies physical SEB, power-cut or institutional proof unless explicitly stated.
- `- [ ]` = **Remaining work**, tagged by why it is still open:
  - **[PARTIAL]** — a foundation or stub exists, but the production requirement is not fully implemented.
  - **[STUB]** — intentionally simplified stand-in (e.g. SQLite stub central, shared staff token, sitting-code-only authenticate).
  - **[SIMULATED ONLY]** — automated simulation passes; physical/real-network proof is missing.
  - **[EXTERNAL]** — depends on Mnara, the school, legal/DPO, physical hardware or a person outside this workspace.
  - **[GATED — DEFERRED]** — deliberately not built yet under the External Validation Gate and Path A decision (§23 "Stop and report"; user direction).
  - **[LATER]** — post-Pilot 1 scope by architecture (not part of the first mock).

**Standing boundaries that apply to every unchecked item below:**
- MOCK-only, staging-only; never connected to Mnara production report cards (ADR 013).
- Synthetic data only until all 10 privacy items close; no student data, rosters, images or student-volunteer dry run before that.
- No `violation` event category; looking away is not misconduct; humans make all misconduct decisions (ADR 009); no images leave the candidate computer in Pilot 1 (ADR 007).
- Never claim Q1 power-loss durability or SEB compatibility from simulations, `fsync` file tests, or non-SEB Chromium runs.
- Never weaken gates if SEB fails; change runtime/profile or journal backend instead (§23).

## Current position (one paragraph)

The **software portion of the §23 durability foundation** is implemented and hardened on `main` (`f26050b` code/tests/schemas, `f729dd6` docs), all Go and TypeScript automated tests pass, and the SEB early-check procedure and tooling are ready. The project is **stopped at the External Validation Gate**. Real SEB, real HTTPS trust on lab machines, real Q1 power-loss durability, the 12 Mnara §27 answers, and all 10 privacy/legal items are **unproven / OPEN**. Camera/frame work and all Pilot 1 product features are **deliberately not started**.

---

## 1. Decisions, scope and ADRs

- [x] Architecture spec v0.2 adopted and moved into `docs/architecture/`.
- [x] Core decisions recorded in spec §25: modular monolith (ADR 001 monolith part), Go/TypeScript/Python stack (ADR 002), full-value answer ops + epoch bump only on transfer (ADR 005), in-page camera health direction (ADR 006), MOCK export/stub receiver and never production (ADR 008), humans decide misconduct (ADR 009).
- [x] ADR 011 standalone file: canonical answer hash v1 (`APEX-ANSWERS-V1`, big-endian length-prefixed encoding, Go + TS parity).
- [x] ADR 012 standalone file: monotonic `seq` across epochs and deduplicated quarantine `(sitting_id, reason, record_type, raw_key)`.
- [x] ADR 013 standalone file: confirmed Mnara boundary — Year 10/11 non-graded mock, supervised lab, standalone APEX, ownership split (Mnara owns students/results/report cards; APEX owns exam versions, sittings, answers, monitoring), MOCK-only/staging-only, Kenya / Data Protection Act 2019 context (context, not approval), SafariStack Django/DRF + Angular + PostgreSQL Mnara system.
- [ ] **[PARTIAL]** Standalone ADR files `001`–`010` in `docs/decisions/` — only 011–013 exist as files; 001–010 exist only as the summary table in spec §25 (spec §25 requires context, alternatives, consequences and revisit conditions for each record).
- [ ] **[PARTIAL]** ADR 001 shared central/edge code — monolith exists, but central `Apply` (`backend/internal/central`) duplicates write logic separately from edge `domain.Service` instead of sharing the sitting/answer/event domain services as ADR 001 proposes.
- [ ] **[EXTERNAL / OPEN]** ADR 003 official SEB first — Decided pending real SEB tests.
- [ ] **[EXTERNAL / OPEN]** ADR 004 lab edge server delivers the exam — Proposed; edge software built, real lab deployment unproven.
- [ ] **[GATED — DEFERRED]** ADR 006 camera health in page inside SEB — Decided in spec, in-page monitor not built yet (only `/seb-check` permission probe exists).
- [ ] **[EXTERNAL / OPEN]** ADR 007 no images or recording in Pilot 1 — Proposed in spec §25; enforced in current code/probe and treated as binding boundary, but formal pilot sign-off is privacy checklist item 10 (OPEN).
- [ ] **[OPEN]** ADR 010 open items — media server choice, AI inference location, first-party desktop client need, data residency are all unresolved (Open in spec §25).

## 2. Contracts and cross-language validation (§23 step 1, §14)

- [x] 15 versioned JSON Schema 2020-12 files in `contracts/schemas/v1/` (`definitions` + 14 message schemas); single source of truth referenced by `$id`.
- [x] Answer operations, answer batches/acks, submit requests, receipts, sitting sync state, event envelopes/batches/acks, transfer request/response, quarantine records, sync batches/acks all covered.
- [x] UTC-only timestamps, UUID fields, `category` enum `technical`/`lifecycle`/`observation`/`staff_action`, **no `violation` category** (`event-envelope` and fixtures enforce this).
- [x] Standalone `event-envelope` strict `schema_version: const 1`; `event-batch` uses `eventBatchItem` so unknown `schema_version >= 1` events pass outer validation and quarantine verbatim.
- [x] `seqOrZero` (`minimum: 0`, safe-integer max) for `ack_seq`, `highest_committed_seq` and `final_seq`; operation `seq` stays `>= 1`.
- [x] Quarantine schema enums cover domain + central needs: `reason` includes `invalid_payload`, `unknown_schema_version`, `content_conflict`, `stale_client`, `stale_epoch`, `invalid_epoch`, `after_deadline`; `record_type` includes `answer_operation`, `event_envelope`, `submission`, `quarantine_record`, `transfer`.
- [x] 32 shared valid/invalid cases in `contracts/fixtures/v1/contract-cases.json` executed and agreeing in **both Go and TypeScript**; 5 canonical answer hash vectors shared and passing in both.
- [x] Runtime schema validation on edge and central for incoming/outgoing messages (`answer-ack`, `sitting-sync-state`, `receipt`, `event-ack`, `sync-ack`, `quarantine-record` validated before commit/return).
- [x] `contracts/README.md` updated to document `seqOrZero`, `eventBatchItem`, verbatim unknown-version quarantine, payload-derived dedup keys, per-item conflict isolation, `sync_id` 409 rule and retention gate.
- [ ] **[GATED — DEFERRED]** Frame contracts (§13.2: `source_id`, `frame_seq`, `captured_at`, monotonic timestamp, width, height, pixel format, image data) — part of §23 step 1, intentionally deferred with the camera prototype.
- [ ] **[GATED — DEFERRED]** Python contract consumer validation against shared fixtures — spec §14.1 requires Python compatibility once Python consumes contracts; no Python consumer exists yet.
- [ ] **[GATED — DEFERRED]** Wire contracts for pilot features — signed exam package (manifest, exam version, media hashes, policy snapshot, SEB config), question content on `GET /sittings/{id}`, result export file format, dashboard snapshot/WebSocket messages, invigilator action requests (pause/grant time/incident note/terminate/accept late answer), audit records, staff accounts/tokens. None exist in `contracts/schemas/v1/` yet.
- [ ] **[LATER]** Contract versioning/migration policy for `schema_version > 1` beyond quarantine (today unknown versions are kept verbatim and flagged, never migrated or applied).

## 3. Edge durability core and answer protocol (§11, F4, Q5)

- [x] Edge SQLite persistence with `journal_mode=WAL`, `synchronous=FULL`, `busy_timeout` (`backend/internal/store/sqlite.go`).
- [x] Commit-before-ack: answer rows and outbox rows written in one SQLite transaction before `AnswerAck`/`Receipt`/`EventAck` returns.
- [x] Full-value `AnswerOperation` (`sitting_id`, `epoch`, `seq`, `question_id`, `value`, `client_time`); idempotent `(sitting_id, epoch, seq)` replay; different content on same key → `content_conflict` quarantine, never overwrite (G10).
- [x] Monotonic sitting-wide `seq` that never resets on transfer/epoch bump (ADR 012).
- [x] Highest continuous `ack_seq` cursor with gap handling (`ack_seq: 0` valid before seq 1 commits).
- [x] Client token binding and `epoch` bump on staff-approved `Transfer`; old epoch / wrong token rejected and quarantined (`stale_epoch`/`stale_client`), never applied to committed answers.
- [x] Quarantine dedup reuses existing `quarantine_id` on identical retry so outbox `dedup_key` stays stable (ADR 012).
- [x] `SyncState` (`GET /api/v1/sittings/{id}`) returns durable state, `highest_committed_seq`, `ack_seq`, active epoch, committed winning answers, non-null receipt when present, and is schema-validated before return.
- [x] Canonical answer hash v1 (SHA-256 over `APEX-ANSWERS-V1` binary encoding) computed from committed winning answers excluding quarantined operations (ADR 011).
- [x] `Submit` enforces active epoch, matching `client_token`, `ack_seq >= final_seq`; writes receipt + single `receipt` outbox row in one transaction; receipt validated against `receipt` schema.
- [x] Submit idempotency by `sitting_id` across `submission_id` changes and edge restarts; `submission_id` belonging to another sitting → HTTP 409 `CONFLICT` (never a SQLite UNIQUE 500).
- [x] `Finalize` service method commits saved consecutive answers (`final_seq` may be 0), issues a schema-valid receipt, sets sitting state to `TIME_EXPIRED`; late/terminal writes quarantined with `after_deadline` and never change committed answers (tested).
- [x] `seb-check` routes and static files (`/seb-check`, `/seb-probe.js`) served by edge under Config Key check with `no-store` caching.
- [ ] **[STUB]** Candidate `Authenticate` (`backend/internal/domain/service.go`): resolves `sitting_code` and **returns the sitting's stored `client_token` to any caller presenting the code**. Identity and code issuance are explicitly stubbed; one-time in-person codes, expiry, seat check and binding a new device token only through approval are **not built** (F3, §18).
- [ ] **[PARTIAL]** Sitting state machine (§9.1) — `ACTIVE`, `SUBMITTED`, `TIME_EXPIRED` exist and `SUBMITTED`/`TIME_EXPIRED`/`TERMINATED`/`CANCELLED` block writes, but `SCHEDULED → CHECKING → ACTIVE`, `SUSPENDED ↔ ACTIVE` (invigilator pause/resume), `TERMINATED` (with reason), `CANCELLED` transitions and "only the server changes state" workflow endpoints are not implemented.
- [ ] **[PARTIAL]** `Finalize` state transition and scheduling — `Finalize` sets `sittings.state = 'TIME_EXPIRED'` after inserting the receipt (spec §9.1 diagram ends at `TIME_EXPIRED → SUBMITTED` after server finalizes); `Finalize` has **no HTTP endpoint** and **no background timer/deadline loop** comparing edge server time to durable `deadline_at`. Deadlines survive restart in storage but nothing fires them automatically.
- [ ] **[PARTIAL]** Connection and central-sync health fields (§9.1) — `ONLINE`/`STALE` (no heartbeat for 10 s)/`OFFLINE` and `PENDING`/`SYNCED`/`CONFLICT` are spec-only; not stored or computed per sitting.
- [ ] **[PARTIAL]** Late-arrival review and acceptance (§11.4) — late ops are quarantined as `after_deadline` (`disposition = 'PENDING_REVIEW'`), and `commitSubmission` can set receipt `status = 'AWAITING_REVIEW'` only if `PENDING_REVIEW` rows exist *at commit time*. Late arrivals arriving after a `SUBMITTED` receipt do **not** update receipt status, and there is **no invigilator review/accept/reject endpoint, no recorded acceptance reason, and no candidate "awaiting review" projection**.
- [ ] **[PARTIAL]** Per-sitting authorization — staff endpoints check a single shared `X-Staff-Token`; candidate endpoints check SEB Config Key + sitting body fields/`client_token`, but there is no per-sitting session credential separating one candidate from reading or posting to another sitting's UUID (`GET /sittings/{id}` returns state + answers + receipt to any SEB-verified caller with the UUID). Tenant (`institution_id`) is stored on sittings but **not enforced** in query/authorization filters or isolation tests (§18, F3).

## 4. Candidate runtime libraries and SEB early-check tooling

- [x] `DurableJournal` (`apps/candidate-web/src/journal.ts`) — writes full-value operation to storage before any network send (`NOT_SAVED_YET`); `SAVED` only on `ACCEPTED` ack with `pendingOperations().length === 0`; `NOT_YET_RECEIVED` on failed send; `CONFLICT_PENDING_REVIEW` on conflicts; `TRANSFER_REQUIRED` on token/state mismatch.
- [x] Journal resume and persistence hardening — reloads token/epoch/ops/`ack_seq` from `localStorage` key `apex.journal.v1.<sitting_id>`; `resume` numbers `nextSeq = max(server highest_committed_seq, local max seq) + 1`; restores `SAVED` on reload when nothing pending; persists `submitted`, confirmed receipt, and one stable `submission_id` via `buildSubmitRequest()`; adopts non-null server receipt in `resume()` and never replays into a submitted sitting.
- [x] `EdgeClient` (`apps/candidate-web/src/client.ts`) — schema-validates `answer-batch`/`answer-ack`, `submit-request`/`receipt`, `event-batch`/`event-ack`; sends `X-SafeExamBrowser-ConfigKeyHash = SHA-256(urlWithoutFragment + configKey)` via WebCrypto and never sends raw `X-SEB-Config-Key`.
- [x] `seb-check.html` + `seb-probe.js` dual-backend probe — writes identical known token + 2 operations to `localStorage` and IndexedDB `durability: 'strict'` (resolved on `transaction.oncomplete`), records `written_at`, write duration, effective durability, elapsed timer, `approx_write_to_inspection_ms` and operator `recorded_delay_ms`; reports exact surviving fields and `pending_seqs` per backend.
- [x] Probe module attachment / IndexedDB upgrade bugs fixed (`onupgradeneeded` store creation, buttons gated until probe handlers attached) and verified in partial real Chromium (`0826b70`).
- [x] Camera permission probe on `/seb-check` requests permission, immediately calls `track.stop()`, analyzes **zero** frames and saves **zero** frames; insecure context fails closed in journal camera test.
- [ ] **[PARTIAL]** Actual candidate exam page/UI — **none exists** (only `seb-check.html`). No question rendering, answer inputs, timer display, `Saved`/`Not saved yet`/`Not yet received`/`Submitted`/`Awaiting review` UI components, or SEB Config Key JS API header wiring on exam API calls from a real page.
- [ ] **[PARTIAL]** Client send/retry loop (§11.2) — `DurableJournal` and `EdgeClient` are passive libraries; there is no background loop flushing pending ops at least every 1 s (proposed) and **no randomized backoff retry scheduler** (needed so a whole lab does not retry simultaneously).
- [ ] **[PARTIAL]** Client submit-on-reconnect queue (G5 client side) — `EdgeClient.submit()` throws on non-2xx and `DurableJournal` persists `submission_id`, but no client controller automatically retries a queued `buildSubmitRequest()` until a receipt arrives or shows `Awaiting central sync` when only edge is reachable. G5 passes at the HTTP harness level only.
- [ ] **[PARTIAL]** §7.1 runtime contract wrapper — `describe()`, `verify()`, `journal`, `camera`, `report()` adapter interface (SEB adapter + dev plain-web adapter) is not implemented as a runtime module; functions live separately in journal/probe/EdgeClient.
- [ ] **[PARTIAL]** Config Key fail-closed policy — edge `verifySEB` treats `SEBConfigKey == ""` as allow-all ("development only"). There is no build/mode guard preventing production/pilot mode from starting without a pinned Config Key or enforcing SEB policy flags.

## 5. Edge → central synchronization and central platform

- [x] Transactional outbox on edge written in the same transaction as domain rows; delivery marks `delivered_at` and records central hashes, **never deletes** rows before `OperatorClose`.
- [x] Authenticated edge→central HTTP sync (`POST /api/v1/edge/sync`, bearer `auth-token` on stub central) with `SyncAck` schema validation before processing.
- [x] Single-session batches: `Sender.SendOnce` picks the oldest pending `exam_session_id` and sends only items from that session (`PendingOutboxForSession`); never mixes sessions in one `SyncBatch`.
- [x] Strict ack coverage on `Sender`: rejects unsent IDs, duplicate IDs and uncovered sent items; conflicted IDs are treated as accounted-for and marked delivered (poison items cannot wedge the outbox forever).
- [x] Central derives canonical `dedup_key` from validated payload (`sitting/epoch/seq`, `event:<id>`, `receipt:<id>`, `quarantine:<id>`, `transfer:<id>`) rather than trusting sender `item.dedup_key`.
- [x] Central authoritative idempotency/conflict checks against domain tables (not just `sync_dedup`): identical answer/event/receipt/quarantine/transfer replays accepted idempotently; differing content → `content_conflict` quarantined, never overwrites; `sync_dedup` records accepted keys only so quarantined items never block later valid items.
- [x] Event dedup ignores server-owned `received_at` on both edge and central; central checks `ev.ExamSessionID == batch.ExamSessionID` (`invalid_payload` on mismatch).
- [x] Central per-item conflict isolation — malformed (`invalid_payload`), conflicting (`content_conflict`) and unknown-version (`unknown_schema_version`) items are quarantined and reported in `sync-ack.conflicts` without rolling back valid sibling items; outer `sync-batch` schema errors still reject the whole request.
- [x] Central quarantine records schema-valid — `record_type` mapping (`receipt`→`submission`), real `reason`, valid UUID `sitting_id` (nil UUID fallback), full `item.Payload` preserved in `raw_payload`, `ON CONFLICT (sitting_id, reason, record_type, raw_key) DO NOTHING` dedup.
- [x] `sync_id` replay identity check — cached ack returned only when `edge_device_id`, `exam_session_id` and canonical request hash (`sync_batch_requests` table) match; mismatch → HTTP 409 `CONFLICT` leaving cached ack untouched.
- [x] Retention gate and session sealing — `OperatorClose` verifies staff token, `pending_outbox == 0`, `unsubmitted_sittings` empty and central hashes equal edge receipt hashes for every sitting; blocked close returns HTTP 409 raw `CloseReport`; close is idempotent; closed sessions sealed (`SESSION_CLOSED`, HTTP 409 on provision, answers, submit, finalize, events, transfer); `PurgeClosedSession` requires closure row + zero unsubmitted sittings (staff HTTP close route `/api/v1/edge/sessions/{id}/close` and `/api/v1/edge/sync/now` exist).
- [ ] **[STUB]** Central storage engine — stub central uses **SQLite** (`CentralMigrations` in `backend/internal/store/sqlite.go`), whereas spec §21 specifies **PostgreSQL** for central. PostgreSQL schema, migrations, connection pool and concurrent multi-edge transactions are **not built**.
- [ ] **[PARTIAL]** Central domain model separation — central `Apply` inserts directly into `answer_ops`/`events`/`submissions`/`transfers`/`quarantine` in `internal/central/server.go` without sharing `domain.Service` invariants; `transfers` on central store hardcoded `staff_id = 'stub'`, `reason = 'stub'` because `TransferResponse` does not carry `staff_id`/`reason`.
- [ ] **[PARTIAL]** Edge device identity and sync signing (§18) — `edge_device_id` is a self-asserted string in `SyncBatch` and auth is one shared bearer token. Device credentials, per-device signatures or mTLS, key rotation, replay windows and revocation are not implemented (`sync_id` idempotency prevents duplicate replay, not forgery by a token holder).
- [ ] **[PARTIAL]** HTTP routes for close finalization/purge and inspection — `PurgeClosedSession` and `Finalize` are service methods callable by tests/Go code only (no HTTP endpoint or staff workflow calls `PurgeClosedSession` or automatic purge after close). Central `GET /api/v1/inspect/sittings/{id}` exists for inspection only.
- [ ] **[GATED — DEFERRED]** Multi-edge / multi-session scale behavior — single-process tests only; no concurrency stress of multiple edges syncing simultaneously to central, no outbox backpressure tuning beyond `BatchSize` and one session per `SendOnce`.

## 6. Release gates G1–G12: simulated vs real proof (§24.1, Q1–Q5)

Every row below must pass **in the real target environment** before Pilot 1 stages. Automated passes are simulations (`docs/testing/failure-harness.md`).

| Gate | Automated simulation status | Physical / real-environment status | Remaining to close for real |
|---|---|---|---|
| G1 Internet off 10 min | `- [x]` Simulated pass (`TestG1G4OutboxSyncDedupAndRetentionGate`, proxy off for flow, 1 run) | `- [ ]` **[SIMULATED ONLY]** | Real 10-minute WAN/internet outage on lab edge + reconnect to central, work continues uninterrupted. |
| G2 One PC off LAN 60 s | `- [x]` Simulated pass (`TestG2ClientOffLANNoFalseSaved`, `offLAN` flag, 1 run) | `- [ ]` **[SIMULATED ONLY]** | Real network disconnect on one physical SEB computer for 60 s; UI shows `Not saved yet`/`Not yet received` (never false `Saved`); syncs without loss. |
| G3 Pull power mid-typing (Q1) | `- [x]` Simulated pass ×20 (`TestG3PowerCutResumeSameAndReplacement`, RAM discarded, `fsync`'d file journal) | `- [ ]` **[EXTERNAL / SIMULATED ONLY]** | Physical power pulls during scripted typing on SEB laptops; resume on same and replacement computers; every entry typed >5 s before cut present. Plus §7 Q1 probe sweep below. |
| G4 Whole lab reconnects at once | `- [x]` Simulated pass (1 batch replay with new `sync_id`, close + purge) | `- [ ]` **[SIMULATED ONLY]** | Whole physical lab reconnecting simultaneously; no manual repair, duplicates or corruption (also note retry backoff missing client-side). |
| G5 Submit while edge unreachable | `- [x]` Simulated pass (`TestG5SubmitWhileEdgeUnreachable`, HTTP listener closed/reopened) | `- [ ]` **[SIMULATED ONLY]** | Real submit button/UI flow with edge down: shows `Not yet received`, queues and sends on reconnect; also needs client submit-retry loop. |
| G6 Unplug camera | `- [ ]` Not implemented | `- [ ]` **[GATED — DEFERRED]** | In-page camera monitor + dashboard alert within 10 s (Q2); exam continues; test physically by unplugging camera. |
| G7 Retry and replay | `- [x]` Simulated pass (3× replay batches/events/submits, 1 op/1 event/1 submission) | `- [ ]` **[PARTIAL]** | Concurrent in-flight duplicate requests (same seq submitted concurrently, not just sequential retries) and network-level duplication tests. |
| G8 Edge unavailable | `- [x]` Simulated pass (`TestG8EdgeUnavailableNoFalseSaved` + TS journal unreachable test) | `- [ ]` **[SIMULATED ONLY]** | Real edge downtime with SEB page open; candidate UI never shows false `Saved` or `Submitted`. |
| G9 Restart edge mid-exam | `- [x]` Simulated pass ×20 (`TestG9EdgeRestartNoAcknowledgedLoss`, closes/reopens SQLite handle) | `- [ ]` **[SIMULATED ONLY]** | Real OS process kill / service crash / edge power cycle mid-exam with clients actively sending. |
| G10 Old PC returns after transfer | `- [x]` Simulated pass (inside G3 subtests: stale epoch/token rejected & quarantined) | `- [ ]` **[SIMULATED ONLY]** | Physical old laptop returning after invigilator transfer to replacement laptop; old writes rejected, kept in quarantine, visible for staff inspection. |
| G11 Result transfer | `- [ ]` Not implemented | `- [ ]` **[GATED — DEFERRED]** | `MOCK` export file + generic adapter reaches stub staging receiver; production transfer refused; idempotent, named-staff-approved, logged. Does **not** prove Mnara integration. |
| G12 Monitoring disabled | `- [ ]` Not implemented | `- [ ]` **[GATED — DEFERRED]** | Run with monitoring/camera component disabled or crashed; answering and submitting still work fully. |

Quality targets (§3.2):
- [ ] **[EXTERNAL / SIMULATED ONLY]** **Q1** (power loss loses nothing typed >5 s before cut while edge/LAN healthy) — `Unproven`; automated tests do not close it.
- [ ] **[GATED — DEFERRED]** **Q2** (camera disconnection visible to invigilator within 10 s) — `Unproven`; monitoring and dashboard not built.
- [ ] **[PARTIAL / EXTERNAL]** **Q3** (lab sitting needs no internet once provisioned) — runtime sync tolerates internet outage in simulation, but **signed pre-provisioning package and package release flow are not built**, and real HTTPS trust without internet on lab machines is unproven.
- [ ] **[LATER]** **Q4** (1,000 concurrent candidates across platform) — requires dedicated load tests (login bursts, saves, reconnect storms, dashboard connections, DB load) later; none run today.
- [x] **Q5** (retried requests never create duplicate answers or submissions) — verified at foundation level in Go/TS tests and simulations (`seq` idempotency, `event_id` dedup, per-sitting submit idempotency, central dedup, `sync_id` binding). Production hardening under concurrent races and full client flows still to be re-verified with pilot UI.

## 7. External Validation Gate — real SEB, HTTPS and Q1 hardware checks (§23 steps 2a/4, `docs/testing/seb-early-check.md`)

This is the active gate. Code and procedure are ready; hardware execution is missing.

Ready (done):
- [x] Early-check procedure written end-to-end (`docs/testing/seb-early-check.md` §§0–9): cert commands, trust options, SEBConfigTool settings, TLS edge + stub central startup, clean-close/kill/power-cut protocols, exact pass criteria and empty result tables.
- [x] `/seb-check` page and `/api/v1/seb-check` JSON check implemented; edge verifies standard `X-SafeExamBrowser-ConfigKeyHash` and SEB 3.3.2+ JS API `SafeExamBrowser.security.configKey` against declared page URL (same-origin check, fragment stripped, constant-time compare); user-agent never accepted.
- [x] Config Key verification tests pass: `TestConfigKeyAndStaffAuthorization`, `TestJSAPIConfigKeyVerifiedAgainstPageURL` (independent SHA-256 vector + 9 live cases), `TestSEBCheckPageServesProbeModule`.
- [x] `.gitignore` excludes `*.key`, `*.pem`, `*.crt`, `*.seb`, `*.sqlite*` and cert folders; procedure keeps private keys outside `C:\HOME\apex` (`$env:USERPROFILE\apex-certs`).
- [x] Automated storage survival simulations pass: `seb-survival.test.ts` (4 tests on `fsync`'d files: clean close, fresh-process kill, simulated RAM loss, cleared storage → `TRANSFER_REQUIRED`) and `seb-probe.test.ts` (5 tests on in-memory IDB double checking `durability: 'strict'` usage and exact survival reporting).
- [x] Partial non-SEB real Chromium check recorded honestly in `docs/testing/chromium-partial-check.md` (clean close + forced Chrome process kills at 0.25–0.8 s; no SEB, no power cut) — **explicitly not Q1 proof**.

Remaining physical/external steps (all **[EXTERNAL]** until executed and recorded):
- [ ] **[EXTERNAL]** Obtain hardware and permissions: a separate Windows 10/11 laptop (not the agent machine) for power cuts, official SEB (pinned version, 3.4+ recommended for JS API + header), `SEBConfigTool.exe`, Go, `openssl`, a **second Windows admin machine on the LAN** (WinRM or pre-created SYSTEM scheduled task for out-of-band kill under kiosk mode).
- [ ] **[EXTERNAL]** School permission to install SEB and import a trusted CA certificate (Mnara survey item 7 — **OPEN**) or use a dedicated non-school test laptop with owner permission.
- [ ] **[EXTERNAL]** Generate CA and edge TLS certs outside the repo, import `ca.crt` into Windows Root store or embed public CA in `.seb`, run TLS edge with `-tls-cert`/`-tls-key` and `-seb-config-key`, and verify **no certificate warning** in real SEB (`window.isSecureContext === true`). Never disable certificate checks (§10.2).
- [ ] **[EXTERNAL]** Build and save `apex-check.seb` per §5 (`removeLocalStorage = false` / session clear OFF at start and end, cache delete OFF, URL filter allows `/seb-probe.js` and API, kiosk mode **Create New Desktop** or **Disable Explorer Shell**, `sendBrowserExamKey = true`, `allowQuit` with test password), then copy the 64-char Config Key *after* final save. Record pinned SEB version + config hash.
- [ ] **[EXTERNAL]** §7 step 1 inside real SEB kiosk mode: all three lines pass — HTTPS/trusted cert `pass`, SEB Config Key verification `pass` (not `NOT ENFORCED`), camera permission `pass` (granted, stream discarded immediately, zero frames saved). Also verify camera works in SEB on target laptop model (spec §7.2 camera in SEB unproven).
- [ ] **[EXTERNAL]** §7a clean SEB quit inside kiosk (with quit password): record exact survival table for **both** `localStorage` and `indexedDB-strict` (token, epoch, `ack_seq`, both operations, `next_seq = 3`, `pending_seqs = [2]`).
- [ ] **[EXTERNAL]** §7b kill **all** SEB processes from outside kiosk (WinRM `Stop-Process`/`Get-Service` block or scheduled SYSTEM task; SEB may run exit handlers only on clean quit, not on `Stop-Process -Force`): record exact survival table for both backends.
- [ ] **[EXTERNAL]** §7c **Q1 hard power-off sweep** (physical power button hold 10–15 s, no graceful shutdown, battery pull only if removable/authorized): **≥6 consecutive trials at the shortest measurable delay (target ≤1 s)** + **3 trials at ~2 s** + **3 trials at ~5 s**, rewriting known entries before every cut and recording `recorded_delay_ms` and raw JSON for **both** backends. **Every trial must pass on a backend for that backend to pass Q1.**
- [ ] **[EXTERNAL]** Document SEB hardware results in `docs/testing/seb-results-YYYYMMDD.md` and fill the step-7 tables in `docs/testing/seb-early-check.md`; delete temporary `$env:USERPROFILE\apex-certs` afterwards per procedure.
- [ ] **[EXTERNAL / CONDITIONAL FIX]** Act on Q1 evidence:
  - If `localStorage` loses recent writes while `indexedDB-strict` survives: migrate `DurableJournal` persistence to IndexedDB `durability: 'strict'` (awaiting `tx.oncomplete`) and re-run unit + real SEB tests.
  - If both backends fail Q1 or camera/HTTPS/Config Key fails in SEB: change SEB profile or change the candidate runtime per §23 — **do not weaken the gates**.
- [ ] **[EXTERNAL]** §23 step 2a physical durability check: one edge server + **two SEB computers** running a **10-question** scripted exam flow on lab hardware — save, pull plug, resume on same computer, transfer/resume on second computer, restart edge — all pass with entries typed >5 s before power cut intact.
- [ ] **[EXTERNAL]** §23 step 4 SEB storage, camera and HTTPS checks on **Mnara's own hardware** (distinct from a personal/test laptop): documented pass on their OS/SEB versions, or a documented runtime change before pilot features.

## 8. Mnara §27 survey and institutional readiness (`docs/outreach/*`)

- [x] Survey tracker separating confirmed decisions from unknowns (`docs/outreach/mnara-survey.md`) and ADR 013 recorded.
- [x] Send-ready clean email body with all 12 remaining questions and no internal paths (`docs/outreach/mnara-survey-email.txt`).
- [ ] **[EXTERNAL — USER ACTION]** Send `docs/outreach/mnara-survey-email.txt` to the Mnara contact (no contact address/email tool configured in this workspace; email has **not** been sent).
- [ ] **[EXTERNAL — OPEN]** Record answers and dates/sources in the tracker for all 12 OPEN items (none may be invented):
  - [ ] **[OPEN]** 1. Exact Year 10 and Year 11 enrolment.
  - [ ] **[OPEN]** 2. Number of working lab computers and how many have working webcams (§26 webcam shortage risk).
  - [ ] **[OPEN]** 3. Operating system and version on each computer (and image/management tooling).
  - [ ] **[OPEN]** 4. Wired vs Wi-Fi lab networking between clients and edge.
  - [ ] **[OPEN]** 5. UPS/generator capacity and runtime including the network switch (§12: without it, switch/edge power loss halts the sitting).
  - [ ] **[OPEN]** 6. Spare machine available for the edge server.
  - [ ] **[OPEN]** 7. Permission to install SEB and import a trusted CA certificate on lab machines.
  - [ ] **[OPEN]** 8. Named invigilators and named exception approvers (e.g. no-camera exceptions).
  - [ ] **[OPEN]** 9. Subjects and question formats for the mock (needed to size F1 authoring and objective auto-marking).
  - [ ] **[OPEN]** 10. Dedicated Mnara staging environment availability and details.
  - [ ] **[OPEN]** 11. Approved staging-only integration interface (if any), named Data Protection Officer, and APEX consent arrangements/required approvals.
  - [ ] **[OPEN]** 12. Devices students have at home (recorded for **future** planning only; remote home is out of Pilot 1 scope).
- [ ] **[EXTERNAL]** Institutional sign-off of the standalone APEX boundary and mock isolation rules in practice (no production report-card credentials or connection configured anywhere).

## 9. Privacy, children's data and legal gate (§19, `docs/privacy/checklist.md`)

Blocks **all real student data** (names, rosters, student images, real exam content) and **all student-volunteer testing including the dry run**.

- [x] Privacy gate document `docs/privacy/checklist.md` maintained with 10 explicit OPEN items, owners and hard-stop rule.
- [x] Starting drafts written (`docs/privacy/consent-process.md`: plain-language baseline, parent/guardian notice, child assent, process steps; `docs/privacy/review-pack.md`: 10 reviewer questions + blank sign-off fields) and linked from checklist; wording made conditional on OPEN SEB/camera permissions.
- [x] Current codebase uses synthetic identifiers and synthetic values only; camera probe saves no frames and stops immediately; no `violation` category exists in schemas.
- [ ] **[EXTERNAL — LEGAL/SCHOOL] Privacy item 1:** Jurisdiction determination and applicable law (Kenya & DPA 2019 confirmed context; ODPC guidance on children's data and formal applicability assessment pending). Owner: Legal / Mnara contact.
- [ ] **[EXTERNAL — LEGAL] Privacy item 2:** DPIA / children's data impact assessment covering camera monitoring and automated analysis risks. Owner: Legal + technical lead.
- [ ] **[EXTERNAL — LEGAL/SCHOOL] Privacy item 3:** Controller/processor roles for school, Mnara and project documented in a signed data processing agreement. Owner: Legal / school.
- [ ] **[EXTERNAL — SCHOOL/LEGAL] Privacy item 4:** Parent/guardian consent process (recorded guardian consent under DPA s.33) and age-appropriate plain-language student notice + student agreement/assent; review and approve `consent-process.md` draft, then actually operate it. Owner: School + legal.
- [ ] **[EXTERNAL — SCHOOL] Privacy item 5:** Real no-camera option with equivalent exam access and **no disadvantage** for families who decline, and the exception workflow to grant it (designed in principle, process and software exception handling not built/confirmed). Owner: School.
- [ ] **[EXTERNAL + PARTIAL CODE] Privacy item 6:** Approved retention schedule for operations, events, receipts, quarantine, exports and camera signals plus working deletion procedure (spec proposes no images stored and technical events/answers deleted or de-identified 90 days after pilot review — **90-day retention/de-identification job is not implemented**; only manual post-close `PurgeClosedSession` exists). Owner: Legal + operations.
- [ ] **[EXTERNAL + PARTIAL CODE] Privacy item 7:** Access control and role matrix (who can read answers, events, quarantine, exports) and matching server enforcement (today only stubs: one shared staff token, unauthenticated-by-identity sitting UUID reads, central bearer token). Owner: Technical lead + school.
- [ ] **[EXTERNAL — SCHOOL/DPO] Privacy item 8:** Student data access, correction and deletion request process with a named contact, plus the tooling to fulfil requests. Owner: School / DPO.
- [ ] **[EXTERNAL — SCHOOL/DPO] Privacy item 9:** Incident contact, escalation path and breach notification procedure documented and agreed. Owner: School / DPO.
- [ ] **[EXTERNAL — TECH/INVIGILATORS] Privacy item 10:** Formal sign-off confirming no images or recording in Pilot 1 (ADR 007) and monitoring never makes misconduct decisions (ADR 009) — needs named technical lead and invigilators to sign `review-pack.md`.
- [ ] **[EXTERNAL]** Send `consent-process.md` and `review-pack.md` to school/legal/DPO reviewers (drafts are **not sent** and **not approved** today).

## 10. Camera health monitoring and AI observations (§13, F6/F7; §23 steps 1 tail, 2b, 3)

All code items below are **[GATED — DEFERRED]** by Path A until the External Validation Gate is reviewed. Privacy rules apply even after unfreezing: consenting adults only for camera development/tests, no frames saved by default, no images leave the candidate computer in Pilot 1.

- [ ] **[GATED — DEFERRED]** Frame JSON Schemas + Go/TS (and Python when added) fixture cases (§13.2 frame contract).
- [ ] **[GATED — DEFERRED]** `services/vision/` Python prototype (directory does not exist — §22 says create directories only when they hold working code): `Frame source -> Analyzer -> Observations` with interchangeable **webcam** and **video file** sources (analyzer cannot tell which it reads).
- [ ] **[GATED — DEFERRED]** Python health observations: `camera_started` (first frame), `camera_disconnected` (track ends/device disappears), `camera_frozen` (no new/changing frame 5 s), `camera_dark` (very low brightness 5 s), `camera_unavailable` (permission refused/busy/missing), `camera_recovered` (healthy frames resume).
- [ ] **[GATED — DEFERRED]** Python module done criteria (§13.2): runs 1 hour with no memory growth; detects unplug, frozen feed and camera already in use; recovers on reconnect without restart; reports measured FPS and resolution; releases camera on normal exit or error; repeatable tests from video files; saves no frames unless a developer explicitly asks.
- [ ] **[GATED — DEFERRED]** In-page camera health monitor inside SEB (ADR 006, F6): no Python on student machines; capability model (§13.1) with identifier, platforms, permission, config, health state (`OK`, `DEGRADED`, `FAILED`, `NOT_PERMITTED`, `EXEMPT`) and event stream; server-side heartbeat/stop-reporting alert ("A monitor that stops reporting is itself an alert"); candidate sees neutral notice and exam continues.
- [ ] **[GATED — DEFERRED]** Candidate camera/no-camera exceptions wired into capability health (`EXEMPT`) so approved no-camera candidates are never flagged as camera failures.
- [ ] **[GATED — DEFERRED]** §23 step 3 thin slice: camera state → edge Go event ingest (using existing `/events` + event schema categories `technical`/`observation`) → plain invigilator list; measured alert within **10 seconds** (Q2 and G6).
- [ ] **[GATED — DEFERRED]** Monitoring-disabled resilience verified (G12): with camera/monitoring off or failing, answering and submitting pass unchanged.
- [ ] **[LATER — EXPERIMENT ONLY]** AI analysis observations (§13.3, F7): face presence, multiple people, head pose, obstruction — **no facial recognition**, audio requires separate review; each observation records type, time, duration, confidence, model version.
- [ ] **[LATER — EXPERIMENT ONLY]** Signal rules: persistence over time (never one frame), observations vs risk signals vs human findings kept as separate record types (§14.2), no observation ever terminates or penalizes a sitting, looking away is not misconduct.
- [ ] **[OPEN / LATER]** Inference location decision (candidate computer vs lab edge server vs central workers — ADR 010): benchmark on real hardware (1 fps × 1,000 candidates = 1,000 fps centrally if centralized) before deciding.
- [ ] **[LATER]** Consenting-adult fairness evaluation before any observation is shown to invigilators: varied lighting, skin tones, glasses, head coverings and camera positions; publish measured false positives and misses.

## 11. Pilot 1 product features and platform build (§23 step 5, F1–F10, §§5–10, 15–18, 21)

All items in this section are **[GATED — DEFERRED]** until External Validation Gate closes (physical SEB/Q1 pass, Mnara hardware answers, and privacy items 1–10 closed/signed off where student data is involved). None of these directories or features exist today.

### 11.1 Module boundaries, tenancy and policy (§5, §6.2, §8)

- [ ] **[GATED — DEFERRED]** Module-owned schemas/tables and interfaces per §6.2 (`identity`, `tenancy`, `examinations`, `scheduling`, `sittings`, `answers`, `events`, `monitoring`, `results`, `integrations`, `audit`; `risk`, `investigations`, `evidence` are Later). Today `backend/internal/domain` + `internal/central` share flat SQLite tables directly rather than enforcing module-owned tables and interfaces.
- [ ] **[GATED — DEFERRED]** Multi-tenancy (`tenancy`): institutions, memberships, tenant scope enforced in **every** server query and authorization check, plus automated cross-institution isolation tests (§18).
- [ ] **[GATED — DEFERRED]** Policy presets and snapshots (§5): `SUPERVISED_LAB` preset resolved into individual settings (`secure_browser_required`, `camera`, `microphone`, `invigilation`, `recording`, `delivery`, `device_transfer_approval`) — code reads settings, never branches on preset name; each sitting stores immutable policy JSON + `policy_version` so later policy edits never rewrite history. (`REMOTE_HOME` preset values may be defined in config but **no remote-home functionality**.)
- [ ] **[GATED — DEFERRED]** `assessment_class` (`MOCK` or `LIVE`) fixed at exam-session creation and immutable thereafter (§8); Pilot 1 sessions hard-restricted to `MOCK`.

### 11.2 F1–F3 Authoring, scheduling, packages and authentication

- [ ] **[GATED — DEFERRED]** **F1 Authoring (Basic):** exams, questions (formats from Mnara survey item 9), exam versions with immutable publishing (`EXAM_VERSION` immutable once published; sitting keeps version it started with), answer keys stored **central only** (never sent to edge or client), basic teacher authoring UI/API.
- [ ] **[GATED — DEFERRED]** **F2 Scheduling:** exam sessions, candidate assignments, sittings generated per candidate (`SCHEDULED` initial state), roster **file import** from Mnara (CSV/approved export — only after privacy checklist closes), mock exam content creation for pilot subjects.
- [ ] **[GATED — DEFERRED]** Signed exam package pipeline (§10.1): built on central before internet goes off, containing exam version + media (hashes, **no answer keys**), candidate list + one-time sitting codes, invigilator accounts, policy snapshot and pinned SEB configuration (one pinned SEB version/config per sitting, §7.2); signature verification on edge; **encrypted at rest** on edge; **released only when an authorized invigilator starts the session**.
- [ ] **[GATED — DEFERRED]** Edge pre-exam **readiness check** that must pass before students enter (package integrity/signature, time sync, disk space, HTTPS cert validity, SEB config, roster counts).
- [ ] **[GATED — DEFERRED]** **F3 Candidate authentication (real):** replace stub `Authenticate` (which returns `client_token` for any code holder) with one-time codes issued in person + seat verification, code expiry/consumption rules, offline-capable verification against edge-held package credentials, proper device `client_token` issuance bound to first authenticated device, and invigilator-approved re-authentication on replacement/transfer (§18 impersonation & second-login controls).
- [ ] **[GATED — DEFERRED]** Staff/invigilator identity (`identity`): individual staff accounts, roles, named invigilator accounts on edge package (replacing single shared `X-Staff-Token`), session management, MFA on central privileged accounts, least-privilege permissions.

### 11.3 F4 Candidate exam UI and time authority

- [ ] **[GATED — DEFERRED]** Production candidate exam web app (in `apps/candidate-web/`) replacing probe-only page: exam question display (objective + written types per survey item 9), navigation, per-question `DurableJournal.recordAnswer` wiring, `/answers` batch sending, `/submit` flow, resume/transfer UX.
- [ ] **[GATED — DEFERRED]** Exam content delivery: extend `GET /api/v1/sittings/{id}` (or package fetch) to serve authorized exam content for the sitting's immutable exam version only after authentication/session start; never expose answer keys.
- [ ] **[GATED — DEFERRED]** Candidate UI status banners matching §11/§12/§24: `Saved` only on verified edge ack; `Not saved yet` when journaled locally; `Not yet received` when submit/retry pending; `Awaiting central sync` indicator when submitted on edge while internet down; `Submitted` only with receipt; `Awaiting review` state tied to real review flow; neutral camera notices; `TRANSFER_REQUIRED` explanation.
- [ ] **[GATED — DEFERRED]** Client scheduler loop: ~1 s batch flush while typing (proposed §11.2), ordered retries of unacknowledged ops with **randomized backoff**, automatic queued-submit retry until receipt, online/edge-reachability detection, clean handling of `ACK` conflicts (`REJECTED_EPOCH`, `PARTIAL_CONFLICT`, `TRANSFER_REQUIRED`).
- [ ] **[GATED — DEFERRED]** Edge time authority and timer (§10.3): durable deadlines immune to edge restart (already stored in `deadline_at`, needs serving/countdown enforcement), client clocks recorded (`client_time`) but never trusted for deadlines, background deadline finalizer calling `Finalize` at `deadline_at` (exposing over staff HTTP route if needed), server-driven invigilator **time grants** that restore lost time and are **logged with a reason** (`time_grants` storage + audit).

### 11.4 F5 Invigilator dashboard and staff actions (§15, §16)

- [ ] **[GATED — DEFERRED]** Create `apps/invigilator-dashboard/` (only when it holds working code, §22) or invigilator-served UI on edge: one row per candidate showing name, seat, sitting state, connection (`ONLINE`/`STALE`/`OFFLINE`), last saved time, camera health (`OK`/`DEGRADED`/`FAILED`/`NOT_PERMITTED`/`EXEMPT`), time remaining, central sync (`PENDING`/`SYNCED`/`CONFLICT`).
- [ ] **[GATED — DEFERRED]** Dashboard feed: `GET /api/v1/exam-sessions/{id}/status` snapshot endpoint (in §15 interface list, **not implemented** today) + **WebSocket** live updates with **polling fallback** (§15); problems sorted to the top; neutral wording only (e.g. "Camera disconnected", never misconduct labels).
- [ ] **[GATED — DEFERRED]** Invigilator actions (all staff-authenticated, role-checked and audited): approve camera/policy exception, approve transfer (device replacement — backend `Transfer` exists, needs staff UI + named approver + reason), grant time, pause sitting (`SUSPENDED`), resume sitting, add incident note, end sitting (`TERMINATED` with reason).
- [ ] **[GATED — DEFERRED]** Late-arrival review queue: list quarantined `after_deadline` (and `content_conflict`/`stale_client`) records for a sitting, let an authorized invigilator accept or reject with a **recorded reason**, update receipt status/hash per approved rule without silent overwrite, and reflect `AWAITING_REVIEW`/final outcome on candidate page (§11.4).
- [ ] **[GATED — DEFERRED]** Quarantine inspection UI for `TRANSFER_REQUIRED`/old-computer operations so old-laptop writes are visibly kept for inspection (G10) — currently only DB rows / central `/inspect/sittings/{id}` raw JSON exist.

### 11.5 F10 Mock results, Mnara export and G11 (§17, ADR 008)

- [ ] **[GATED — DEFERRED]** Objective marking module: automatically mark objective items from central answer keys in APEX; **written answers left unmarked** (§17).
- [ ] **[GATED — DEFERRED]** `MOCK` result export file containing candidate ID, exam version, saved answers, objective marks and `MOCK` label (exact JSON/CSV schema added to `contracts/` and validated).
- [ ] **[GATED — DEFERRED]** Generic school-system integration adapter (`integrations`) + stub staging receiver implementing `POST /api/v1/integrations/results` (§15 — **not implemented** today); transfer log table recording every attempt and outcome.
- [ ] **[GATED — DEFERRED]** Hard production refusal (G11, §17): adapter refuses to send `MOCK` results to any production endpoint/report-card system; APEX never holds Mnara production report-card write credentials in Pilot 1; integration to Mnara staging happens only if survey items 10–11 approve an interface (export file + stub receiver is sufficient for G11 by itself).
- [ ] **[GATED — DEFERRED]** Controlled result transfer properties: idempotent transfers (stable transfer/export IDs), explicit approval by a **named staff member**, append-only logging, passing **G11** in the test lab.

### 11.6 Audit, security, deployment and observability (§18, §21)

- [ ] **[GATED — DEFERRED]** Append-only `audit` log on edge and central for all sensitive actions (authentication events, transfers, epoch changes, exceptions, time grants, pause/resume/terminate, late-arrival review decisions, result export approvals/transfers, operator close/purge, staff logins). Must record actor identity, role, timestamp, target sitting/session, action, reason, policy version. Today `transfers` exists but no general audit log or staff actor propagation exists (`staff_id` is `'stub'` on central).
- [ ] **[GATED — DEFERRED]** Central migration from SQLite stub to **PostgreSQL** (§21) and environment separation: `development` (synthetic data only), `staging` (Mnara staging / rehearsal), `pilot` — real student data never enters development; config/secrets management outside repo.
- [ ] **[GATED — DEFERRED]** Security threat controls (§18): staff least privilege + MFA on central privileged accounts; server-enforced tenant and per-sitting authorization + automated cross-tenant/cross-sitting access tests; encrypted exam package at rest and key release on start; HTTPS everywhere on lab LAN with trusted CA procedure documented and repeatable (no disabling cert checks); device identity/signatures on edge→central sync; edge disk encryption, physical lock/location procedure, verified post-close data removal (`PurgeClosedSession` exists at service layer, wire to operator runbook/UI).
- [ ] **[GATED — DEFERRED]** Staff and invigilator runbooks including explicit honest statement to school: **a camera cannot show that a candidate is alone or has no other device** (§18).
- [ ] **[PARTIAL]** Structured logging: `log/slog` JSON handlers are configured in `cmd/edge/main.go` and `cmd/central/main.go`. Remaining: structured request/domain event logging and metrics for active and stale sittings, save latency, **oldest unsynced item age**, camera failures and **disk space**; health checks beyond `/healthz` (edge `/healthz` reports `pending_outbox` and time only); automated audit/test proof that **logs never contain answers, sitting codes or images**.
- [ ] **[GATED — DEFERRED]** Operator tooling for session lifecycle: HTTP routes + UI/runbook for `Finalize`, `OperatorClose`, `PurgeClosedSession` (currently service-only for finalize/purge) with staff authorization and audit records.

## 12. Release verification in the test lab and Pilot 1 stages (§23 step 6, §24.2–24.3)

### 12.1 Full release-gate pass before dry run

- [ ] **[EXTERNAL / GATED]** **All 12 release gates G1–G12 pass in the test lab on target-like hardware and network**, including the physical environment columns in §6 above (spec §24.2 stage 2 explicitly requires "All gates already passed"; dry run stage 1 is for consenting volunteers after privacy sign-off, with every failure injected and reviewed).
- [ ] **[SIMULATED + PHYSICAL]** Repeat G3 and G9 at least the proposed **20 times each** physically (not only in simulation); one success never closes a reliability gate.
- [ ] **[PARTIAL → REQUIRED]** Concurrency and real-network fault testing beyond sequential harness scripts: simultaneous duplicate submits/batches in flight, whole-lab reconnect storm, multi-hour soak with edge restart, central unreachable for extended period.

### 12.2 Pilot 1 operational readiness (§24.3, §26)

- [ ] **[EXTERNAL]** Backup power (UPS) for edge server and network switch sized to cover target outage runtime (depends on survey items 5–6; §12 single-point-of-failure note).
- [ ] **[EXTERNAL]** Printed paper copies of the mock present in the exam room.
- [ ] **[EXTERNAL]** A named person with authority to **stop the session and switch to paper**, briefed and present.
- [ ] **[EXTERNAL]** Documented **day-before readiness check** and **pre-entry readiness check** (both executed and signed).
- [ ] **[EXTERNAL]** Written incident log template/process and post-sitting reconciliation procedure comparing **submissions against attendance** after every sitting (pilot uses incident log in place of F9 case management).
- [ ] **[EXTERNAL]** Runbooks and **second trained operator** (§26 risk: one person holding all knowledge).
- [ ] **[EXTERNAL]** Named privacy/incident contacts reachable during every sitting (from privacy items 8–9).

### 12.3 Three Pilot 1 stages (each stage reviewed before proceeding; MOCK-only)

- [ ] **[EXTERNAL — BLOCKED BY PRIVACY GATE]** **Stage 1 — Dry run:** ~5 consenting volunteers (consent + privacy checklist 1–10 fully closed; adult volunteers or approved guardian-consented participants per legal review), synthetic/non-graded mock, **inject every failure** (internet down, LAN drop, power cut, laptop swap/transfer, edge down/restart, camera unplug, result export to stub, monitoring disabled); record and review every incident.
- [ ] **[EXTERNAL — BLOCKED]** **Stage 2 — One sitting:** 20–30 Year 10/11 students limited by working computers, **only after all release gates have passed** and Stage 1 reviewed and approved; no grade consequences (non-graded mock).
- [ ] **[EXTERNAL — BLOCKED]** **Stage 3 — Full cohort:** rotating sittings of Year 10 and Year 11 after Stage 2 review and approval.
- [ ] **[RULE — ENFORCED OPERATIONALLY]** Stop a pilot stage immediately if **any acknowledged answer is lost, any false confirmation (`Saved`/`Submitted`) appears, student data is exposed, or a result reaches production** (§24.3). Record stop/restart decision in writing.

## 13. Later milestones — explicitly NOT part of Pilot 1 (§20, §23 step 7, §26)

- [ ] **[LATER]** **F8 Evidence module** — provenance, access control, retention/expiry for evidence; S3-compatible object storage with checksums and restricted access (spec §6.2/§21).
- [ ] **[LATER]** **F9 Investigations, risk signals and cases** — `risk` policy-rule module combining observations into signals (persistence over time, never one frame); `investigations` cases with state machine `OPEN → UNDER_REVIEW → AWAITING_RESPONSE → DECIDED → APPEALED → RECONSIDERED` plus `NEEDS_EVIDENCE` review loop (§9.2); every decision records reviewer, time, evidence, reasoning and policy version; humans alone decide misconduct.
- [ ] **[LATER]** **Q4 1,000 concurrent candidates** — separate load tests for login bursts, answer saves, reconnect storms, dashboard WebSocket connections and database load on central PostgreSQL; publish measured limits before claiming 1,000.
- [ ] **[LATER]** **Edge high availability before any graded exam** — single edge server is an accepted single point of failure **for the non-graded mock only** (§12); graded exams require a tested standby/replica or continuous copy to a second machine. Evaluate standby SQLite replication vs managed options; message broker / Redis only if measured need (§21: no Kubernetes, Kafka or custom media server).
- [ ] **[LATER — OUT OF PILOT 1 SCOPE]** **§20 Remote home examinations** — must be answered first: family device survey incl. Android-only homes that cannot run SEB (survey item 12 covers home devices only), bandwidth/data costs, offline working limits and SEB offline support, identity verification without invigilator, family-on-camera privacy and consent, proctor-to-candidate supervision ratios. Would reuse sitting/answer/event contracts with delivery moved to central; WebRTC via an established media server and S3 retained clips with checksums/expiry — **neither is built or planned for Pilot 1**.
- [ ] **[LATER — SEPARATE APPROVAL]** Live graded examinations (`assessment_class = LIVE`), production Mnara report-card integration (only through an approved, tested interface and separate institutional/legal sign-off — never implied by Pilot 1), evidence retention at scale, and any multi-region/data-residency deployment choices from ADR 010.

---

## Critical path: what unblocks construction next (in order)

1. **[EXTERNAL / USER]** Send `docs/outreach/mnara-survey-email.txt` to Mnara and record the 12 answers in `docs/outreach/mnara-survey.md` (unblocks hardware/OS/UPS/camera count, SEB install permission, invigilators, mock question types, staging interface and DPO identification).
2. **[EXTERNAL / PARALLEL]** Route `docs/privacy/consent-process.md` and `docs/privacy/review-pack.md` to school/legal/DPO reviewers; work items 1–10 in `docs/privacy/checklist.md` to signed closure. This runs in parallel with non-student-data engineering and blocks all student data and dry runs until done.
3. **[EXTERNAL / HARDWARE]** Provision a separate Windows laptop with official pinned SEB, local CA trust and a second admin machine on the LAN (consenting adult, synthetic data); execute `docs/testing/seb-early-check.md` §§3–7a/7b/7c and fill the result tables — especially the ≥6 shortest-delay + 3 × ~2 s + 3 × ~5 s hard power-off sweep for both `localStorage` and IndexedDB strict.
4. **[CONDITIONAL CODE FIX]** If Q1 fails on `localStorage`, migrate `DurableJournal` to IndexedDB `durability: 'strict'` and re-verify; if SEB itself fails a gate, change profile or runtime, never weaken gates.
5. **[EXTERNAL / STEP 2a & 4]** Complete two-SEB-computer plug-pull/resume/edge-restart test and Mnara-hardware SEB/HTTPS/camera verification on consenting adults with synthetic content.
6. **[DECISION GATE]** Review External Validation Gate evidence (real SEB/Q1 results + Mnara survey answers + privacy status) with the project owner. **Only after that review** lift Path A deferrals in the spec §23 order: frame contracts → camera prototype (`services/vision`) + in-page health monitor → thin slice step 3 (camera alert <10 s) → Pilot 1 features step 5 behind closed privacy gates → release-gate lab verification G1–G12 → Pilot 1 stages 1–3.
