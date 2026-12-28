# Automated failure harness: coverage and run counts

Run from `backend/`:

```powershell
go test ./... -count=1
# G3 and G9 default to 20 repetitions each (§24.1 proposed: 20 each).
$env:APEX_GATE_REPEAT = "20"   # override repetitions for G3/G9
go test ./tests -count=1 -v
```

Shared contracts in both languages:

```powershell
go test ./internal/contracts -count=1
# in apps/candidate-web:
npm test
npm run typecheck
```

The harness starts real `httptest` HTTP servers for edge and stub central, real SQLite databases with `WAL` + `synchronous=FULL`, a toggleable reverse proxy between edge and central (internet up/down), a file-backed candidate journal written with `fsync` (power cut simulated by discarding in-memory candidate state and reconstructing from disk), and process-level edge restarts that close and reopen the SQLite handle. **All rows below are simulations, not hardware tests.** See `docs/testing/seb-early-check.md` for the real SEB / hardware check.

## Gate-by-gate: what is simulated and how many times it ran

Counts are for one `go test ./... -count=1` run with the default `APEX_GATE_REPEAT=20` (§24.1 proposes 20 each for G3 and G9).

| Gate | Test | Simulated | Runs | What is NOT simulated |
|---|---|---|---|---|
| G1 | `TestG1G4OutboxSyncDedupAndRetentionGate` | Internet proxy off for the whole answering + event + submit flow; outbox queues; proxy back on; one `sync/now` delivers 5 answers, 1 event, 1 submission. | 1 | 10-minute real WAN outage, real school network. |
| G2 | `TestG2ClientOffLANNoFalseSaved` | One candidate's `offLAN` flag blocks its sends while the edge stays healthy for another client; 1 answer typed offline; no `ACCEPTED` ack; reconnect syncs 2 answers. | 1 | 60-second real Wi-Fi/LAN disconnect on a physical SEB computer. |
| G3 | `TestG3PowerCutResumeSameAndReplacement` | 20 typed+acked answers; in-memory candidate discarded, journal/token reloaded from `fsync`'d file; resume from `highest_committed_seq`; 1 new answer; unrecognized fresh token → `TRANSFER_REQUIRED`; staff transfer bumps epoch and rotates token; old client's 2 operations rejected and quarantined; replacement writes and wins. | **20** (subtests `run_0`…`run_19`) | Real pull-the-plug power cut, disk flush behavior, real SEB storage persistence (Q1). |
| G4 | `TestG1G4OutboxSyncDedupAndRetentionGate` | Whole lab reconnects; outbox drains; one duplicate full-batch replay with a new `sync_id` confirms no duplicates; edge retains copies until `OperatorClose` verifies all sittings submitted, zero pending outbox and central's matching answer hash, then `PurgeClosedSession` deletes. | 1 | Many simultaneous machines reconnecting. |
| G5 | `TestG5SubmitWhileEdgeUnreachable` | 1 answer typed offline; edge HTTP listener closed; submit cannot get a receipt; edge restarted; queued answer synced and submitted. | 1 | Real edge power failure, real submit UI state. |
| G6 | — | **Not covered.** Camera unplug alert (later camera prototype / pilot). | 0 | Entire gate. |
| G7 | `TestG7RetriesAndReplayNoDuplicates` | 1 answer batch (with the same op duplicated inside it) replayed 3 times with new `batch_id`, 1 event replayed 3 times, 1 submit replayed 3 times; asserts 1 op, 1 event, 1 submission. | 1 | Arbitrary concurrency / network-level request duplication. |
| G8 | `TestG8EdgeUnavailableNoFalseSaved` | Edge listener closed after 1 acked answer; 1 answer typed during outage; no `ACCEPTED` ack; edge restarted and both answers recovered. | 1 | Real edge downtime, browser UI "Saved" rendering (covered by TS journal test). |
| G9 | `TestG9EdgeRestartNoAcknowledgedLoss` | 10 answers typed+acked; edge stopped and reopened on the same SQLite file; resume; 1 new answer; all 11 present. | **20** (subtests `run_0`…`run_19`, 20 edge restarts) | Real OS process kill/power cut of the edge machine. |
| G10 | `TestG10ConflictsQuarantinedNeverOverwrite` | 1 operation with the same `(sitting_id, epoch, seq)` but different value sent; `PARTIAL_CONFLICT` with `content_conflict`; 1 quarantine row; committed answer unchanged. | 1 | Malicious tampering with the SQLite database on disk. |
| G11 | — | **Not covered.** Result export to stub staging receiver / production transfer refusal (pilot features). | 0 | Entire gate. |
| G12 | — | **Not covered.** Monitoring service disabled (pilot features). | 0 | Entire gate. |

## Extra harness assertions (1 run each unless noted)

| Test | Simulated | Runs |
|---|---|---|
| `TestConfigKeyAndStaffAuthorization` | Missing `X-SafeExamBrowser-ConfigKeyHash` → 403; wrong hash → 403; real URL-hashed `SHA256(requestURL + Config Key)` → 200; SEB 3.3.2+ JS API `X-Apex-SEB-Config-Key` + `X-Apex-SEB-Page-URL` fallback → 200; transfer without/with `X-Staff-Token` → 403/200. | 1 |
| `TestJSAPIConfigKeyVerifiedAgainstPageURL` | Independent SHA-256 vector for `https://localhost:8443/seb-check?session=1` + 9 live cases: JS API value with declared page URL → 200; fragment stripped → 200; different query/path, API-request-URL hash, different origin, missing page URL, wrong Config Key → 403; standard SEB HTTP header → 200. | 1 (9 subtests) |
| `TestSEBCheckPageServesProbeModule` | `/seb-check` and `/seb-probe.js` served from `-seb-check-html` directory; both reject wrong Config Key with 403. | 1 |
| `TestOperatorCloseBlockedUntilHashesMatch` | `OperatorClose` before outbox sync → conflict (409-equivalent), no deletion. | 1 |
| `TestDeadlineFinalizeAndLateArrivalsQuarantined` | `Finalize` commits saved answer; 1 late offline answer → `after_deadline` quarantine, receipt hash unchanged, quarantine synced to central. | 1 |

## Foundation regression tests (`backend/tests/regression_test.go`)

Each test below was written to reproduce a confirmed foundation defect and **failed before the production fix, then passed after**. All run over real HTTP (`httptest`) and real SQLite files (still simulations of failures, not hardware power cuts).

| Test | Defect covered | Runs |
|---|---|---|
| `TestSubmitIdempotencyContract` | Per-`sitting_id` submit idempotency (same or different `submission_id`, across edge restart) returns the stored receipt without creating a second outbox receipt; `submission_id` reuse across different sittings returns HTTP 409 `CONFLICT` instead of a 500. | 1 |
| `TestEventUnknownSchemaVersionQuarantinedWithRawPayload` | `schema_version: 2` event with extra fields in an `event-batch` is quarantined verbatim (all unknown fields preserved) with `unknown_schema_version` and reported in `event-ack.conflicts`, while a valid v1 sibling in the same batch is accepted. | 1 |
| `TestZeroSequenceCursorsAndBlankFinalizeSync` | Out-of-order commit (`seq=2` before `seq=1`) yields schema-valid `ack_seq: 0` acks and `sitting-sync-state`; blank `Finalize` yields `final_seq: 0` receipt; both sync cleanly to central. | 1 |
| `TestCentralPoisonAndConflictingItemsIsolated` | One mixed sync batch containing a malformed item, content conflict, unknown-version event, wrong-session event and valid items commits valid items and quarantines bad ones with schema-valid `quarantine-record` rows and exact `sync-ack.conflicts` (no batch abort, no UNIQUE 500, no raw `dedup_key` trust, quarantined keys do not block later valid items). | 1 |
| `TestCentralSyncIDReplayChecksBatchIdentity` | Identical `sync_id` replay returns cached ack; same `sync_id` with changed payload, different `exam_session_id` or different `edge_device_id` returns HTTP 409 without applying changes or altering the cached ack. | 1 |
| `TestOperatorCloseBlocksUnsubmittedSittingsAndSealsSession` | `OperatorClose` refuses (HTTP 409, `unsubmitted_sittings`) when a sitting has no receipt even with synced answers; repeat close is idempotent; closed session rejects new answers/submits/events/transfer with `SESSION_CLOSED` (409); `PurgeClosedSession` refuses without closure. | 1 |
| `TestSenderNeverMixesExamSessionsInOneBatch` | Pending outbox items from two `exam_session_id`s are sent in separate single-session `sync-batch` requests in oldest-session order. | 1 |

## Shared contract and SEB survival tests

| Suite | What it runs | Runs |
|---|---|---|
| `backend/internal/contracts/contracts_test.go` | 32 shared valid/invalid schema cases + 5 canonical answer hash vectors from `contracts/fixtures/v1/`. | 1 each (Go) |
| `apps/candidate-web/test/contracts.test.ts` | Same 32 shared cases + 5 hash vectors. | 1 each (TypeScript) |
| `apps/candidate-web/test/journal.test.ts` | 6 tests: journal/token power-cut reconstruction, resume numbering, token loss → `TRANSFER_REQUIRED`, no false `Saved`, camera stream stopped, insecure context fails closed. | 1 each |
| `apps/candidate-web/test/regression.test.ts` | 5 tests: persisted `submitted`/`receipt`/stable `submission_id` across journal reloads, `resume` adopts server receipt without replaying into a submitted sitting, `SAVED` state after reload/resume with nothing pending, shared-schema zero-cursor cases, `EdgeClient` sending `X-SafeExamBrowser-ConfigKeyHash` (never raw `X-SEB-Config-Key`) for the exact request URL against a local HTTP mock and accepting zero-seq acks. | 1 each |
| `apps/candidate-web/test/seb-survival.test.ts` | 4 tests on real `fsync`'d file storage writing a known token and 2 known entries, then reporting exact survival after (1) clean close/reopen, (2) fresh OS process with no graceful shutdown (kill), (3) simulated power loss with RAM discarded, (4) cleared profile/localStorage → `TRANSFER_REQUIRED` with token and operations lost. | 1 each |
| `apps/candidate-web/test/seb-probe.test.ts` | 5 tests on the browser probe module (`seb-probe.js`): exact known token + 2 entries in `localStorage` and IndexedDB `durability: 'strict'` (in-memory IDB double modeling `onupgradeneeded` and rejecting `createObjectStore` outside an upgrade), exact delay recording (`written_at`, `approx_write_to_inspection_ms`, `recorded_delay_ms`), and cleared-backend loss reports. Simulates the IDB API contract; does not prove real Chromium/CEF disk flush. | 1 each |

Repetitions are configurable with `APEX_GATE_REPEAT` for G3 and G9; the counts above are what `go test ./... -count=1` executed in the final verification run.

## What remains unproven

- **Q1 hardware power loss:** `synchronous=FULL` + `fsync` only proves durability if the lab disk honours flushes. Real pull-the-plug verification on a Windows computer with official SEB is still required (§23 step 2a / step 4; `docs/testing/seb-early-check.md`).
- **Real SEB behavior:** Config Key header, HTTPS trust, camera permission and SEB storage persistence must be checked in actual SEB.
- **G6, G11, G12** and camera/frame contracts belong to later milestones.
