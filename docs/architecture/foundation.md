# Apex durability foundation

Scope: §23 current scope of `docs/architecture/Examination-Platform-Architecture (1).md` v0.2. This milestone delivers wire contracts tested in Go and TypeScript, the durability core with an automated failure harness, the edge-to-central transactional outbox against a stub central, and the protocol/page for an early check in real SEB over HTTPS. It stops before pilot features (authoring, sittings, dashboard, results, framing contracts, camera prototype).

## Components

| Path | Role |
|---|---|
| `contracts/schemas/v1/*.schema.json` | Single source of truth for all wire messages (JSON Schema draft 2020-12, UTC-only timestamps, no `violation` category). |
| `contracts/fixtures/v1/contract-cases.json` | 32 shared valid/invalid cases executed by Go and TypeScript validators. |
| `contracts/fixtures/v1/answer-hash.json` | 5 shared canonical answer hash vectors executed by Go and TypeScript. |
| `backend/internal/contracts` | Schema registry, strict decode, Go wire types, canonical answer hash v1. |
| `backend/internal/store` | SQLite open with `journal_mode=WAL`, `synchronous=FULL`, `busy_timeout=5000`, `foreign_keys=ON`, one connection per process, idempotent migrations. |
| `backend/internal/domain` | Durability service: authenticate stub, resume state, answer ingest, submit, deadline finalize, event ingest, transfer, operator close, purge. |
| `backend/internal/edge` | Lab HTTP API, pinned SEB Config Key check, staff-token check, outbox sender. |
| `backend/internal/central` | Stub central receiver: dedup by item key, conflict quarantine, central-computed answer hashes, commit before ack. |
| `backend/cmd/edge`, `backend/cmd/central` | Binaries; edge supports HTTPS via `-tls-cert`/`-tls-key`. |
| `apps/candidate-web` | Shared schema validation, canonical hash, durable journal and client token (in `localStorage` key `apex.journal.v1.<sitting_id>`) with persisted submission state/receipt and stable `submission_id`, resume/retry/send/submit client (`EdgeClient` computes and sends `X-SafeExamBrowser-ConfigKeyHash = SHA-256(request URL + Config Key)` when given `configKey`, never sending the raw key in `X-SEB-Config-Key`), SEB early-check page (`seb-check.html`) with shared probe module (`seb-probe.js`) testing both `localStorage` and IndexedDB `durability: 'strict'`. |
| `backend/tests` | Automated failure harness over real HTTP servers and SQLite (see `docs/testing/failure-harness.md`). |

## Durability rules

- **Full-value answer operations** (ADR 005): each operation carries `sitting_id`, `epoch`, `seq`, `question_id`, full `value`, UTC `client_time`. No deltas.
- **Monotonic `seq`** (ADR 012): `seq` increases by one per operation and never resets on epoch bump. On restart the client asks `/api/v1/sittings/{id}` for `highest_committed_seq`, replays journal entries above it, and numbers new operations after `max(server highest_committed_seq, local journal max seq) + 1`.
- **Operation key** `(sitting_id, epoch, seq)`: identical replay ignored; same key with different content is rejected, quarantined, logged and never overwritten.
- **Same-client proof**: the client token is issued by `/api/v1/sittings/authenticate` and persisted with the journal in SEB browser `localStorage` under `apex.journal.v1.<sitting_id>` (scoped to origin, stored under `%LOCALAPPDATA%\SafeExamBrowser\`). If it survives restart, work continues in the same epoch. If SEB storage is cleared and the client returns with an unrecognized token, the server returns `TRANSFER_REQUIRED`; a new epoch and client token require invigilator approval (`POST /api/v1/sittings/{id}/transfer`). The old client's writes are quarantined. SEB settings that clear browser session/localStorage erase the token and journal (see `docs/testing/seb-early-check.md` §8). `localStorage` gives a synchronous `setItem` commit without an `fsync` guarantee; IndexedDB `durability: 'strict'` (awaited `transaction.oncomplete`) is the candidate replacement if real SEB hard power-off tests show recent `localStorage` writes are lost.
- **Commit before ack**: domain rows and outbox rows commit in one SQLite transaction before `AnswerAck`, `Receipt` or `EventAck` is returned. `Saved` appears only after `ack_seq >=` the highest local journal seq and `status == ACCEPTED` (and after reload/resume when nothing is pending). Edge or internet failure shows `Not saved yet` or `Not yet received`, never `Saved`. Sequence cursors and `final_seq` allow `0` (`ack_seq = 0` before first consecutive commit or across a seq gap; `final_seq = 0` for blank finalization); operation `seq` stays ≥ 1.
- **Submit**: first submission requires active epoch/token and `ack_seq >= final_seq`, computes canonical answer hash v1 from committed operations, validates the receipt against `receipt`, and writes the receipt in the same transaction as its single outbox entry. Submit is idempotent **per `sitting_id`**: once submitted, repeat submits (same or new `submission_id`, including after an edge restart) return the stored receipt; reusing a `submission_id` that belongs to another sitting returns HTTP 409 `CONFLICT` (never a SQLite UNIQUE 500). On the client, `DurableJournal` persists the generated `submission_id`, `submitted` flag and confirmed/adopted receipt across restarts; `resume` adopts a non-null server receipt (e.g. deadline `Finalize`) and never replays operations into an already-submitted sitting.
- **Events**: dedup by `event_id`, ignoring the server-owned `received_at` on both edge and central. Unknown `schema_version` values in an `event-batch` pass `eventBatchItem` validation and are quarantined **verbatim** with `unknown_schema_version` (preserving fields unknown to v1) while valid v1 siblings in the same batch are accepted; standalone `event-envelope` schema remains `schema_version: 1` only. Content conflicts are quarantined with `content_conflict`; no `violation` category exists.
- **Outbox and central sync**: edge `Sender` sends one batch per `exam_session_id` (never mixing sessions in one batch). Central stores operation streams, events, receipts and quarantined records; it derives canonical dedup keys from validated payloads rather than trusting `item.dedup_key`, and checks committed domain rows for idempotency/conflicts. Per-item failures are isolated: malformed payloads (`invalid_payload`), conflicting content (`content_conflict`) and unknown event versions (`unknown_schema_version`) become schema-valid `quarantine-record` rows and `sync-ack.conflicts` entries without rolling back good items or wedging the outbox. Cached `sync_id` responses are returned only for the identical `edge_device_id`, `exam_session_id` and item set (otherwise HTTP 409 `CONFLICT`, cached ack unchanged). Central acks only after commit and validates `SyncAck` against `sync-ack`. Edge `Sender` requires every sent `outbox_id` to be accounted for exactly once and never references unsent IDs. Edge never deletes anything on delivery — it only marks `delivered_at` and records central's computed answer hashes. Deletion is allowed only after `OperatorClose` verifies zero pending outbox items, **zero unsubmitted sittings in the session** (`CloseReport.unsubmitted_sittings` on 409), and matching central/edge hashes for every sitting, followed by an explicit `PurgeClosedSession`. `OperatorClose` is idempotent, seals the closed session against further writes (`SESSION_CLOSED`, HTTP 409), and `PurgeClosedSession` refuses to run without a closure row.

## Stubs and boundaries for this milestone

- **Confirmed Mnara pilot context (ADR 013):** Year 10 and Year 11 non-graded mock in a supervised school computer laboratory; APEX is standalone; Mnara owns student records and final academic results, APEX owns examination versions, sittings, answers and monitoring; Mnara operates in Kenya and its published privacy policy references the Kenya Data Protection Act 2019. The first pilot is **MOCK-only and staging-only**, never connected to production report cards, and excludes remote-home functionality. Lab network and edge configuration stay adaptable because hardware, OS, power, staging environment, integration interface, SEB install permission and named consent/DPO contacts remain **OPEN** (`docs/outreach/mnara-survey.md`). No physical reliability, SEB compatibility or pilot readiness is claimed until the corresponding tests pass. Confirmed Kenya / Data Protection Act context does **not** close the privacy/legal checklist.
- `/api/v1/sittings/authenticate` maps a one-time sitting code to the durable client token; real identity and exam package signing come later.
- `X-Staff-Token` stands in for invigilator/operator approval.
- SEB Config Key verification (`-seb-config-key`) follows SEB's specification: the server expects `X-SafeExamBrowser-ConfigKeyHash = SHA256(absolute request URL without fragment + Config Key)` (compared in constant time). For SEB 3.3.2+ Windows JS API `SafeExamBrowser.security.configKey`, the page forwards the value in `X-Apex-SEB-Config-Key` together with the exact page URL it was calculated from in `X-Apex-SEB-Page-URL`; the edge verifies `SHA256(declared page URL without fragment + Config Key)` and requires the declared URL to be same-origin with the API request. No user-agent string is accepted.
- Central is a stub receiver with inspect endpoint; it does not implement result transfer or Mnara staging.
- Answer hash v1 is specified in `contracts/README.md` (ADR 011).
- Synthetic data only. Privacy gates in `docs/privacy/checklist.md` block student data and the dry run.
- The real SEB HTTPS early check requires lab hardware, a school CA certificate and SEB binary; see `docs/testing/seb-early-check.md`.

## HTTP endpoints (edge)

| Method | Path | Purpose |
|---|---|---|
| `GET` | `/healthz` | Liveness plus `pending_outbox` |
| `GET` | `/seb-check` | Early-check HTML page (Config Key enforced when set) |
| `GET` | `/api/v1/seb-check` | Config Key / HTTPS hint JSON |
| `POST` | `/api/v1/sittings/authenticate` | Sitting code → durable client token, epoch, highest committed seq |
| `GET` | `/api/v1/sittings/{id}` | Resume state: active epoch, ack/highest seq, answers, receipt |
| `POST` | `/api/v1/sittings/{id}/answers` | Ingest `answer-batch`, return `answer-ack` |
| `POST` | `/api/v1/sittings/{id}/submit` | Submit with `final_seq`, return canonical `receipt` |
| `POST` | `/api/v1/sittings/{id}/events` | Ingest `event-batch`, return `event-ack` |
| `POST` | `/api/v1/sittings/{id}/transfer` | Staff-approved epoch bump and client-token rotation |
| `POST` | `/api/v1/edge/sync/now` | Trigger one outbox batch send (single `exam_session_id`) |
| `POST` | `/api/v1/edge/sessions/{id}/close` | Operator close gate (returns 409 with report when blocked) |

Central stub: `POST /api/v1/edge/sync`, `GET /api/v1/inspect/sittings/{id}`, `GET /healthz`.
