# APEX Delivery Board — Wave 2 (L-01–L-07)

Scope: **synthetic/local only**, branch `main`. Commits and pushes happen only with explicit user approval (the Wave 1 commit `43b8e25` and Slice 1 commit `dbfb6ba`, including pushing `main` to `origin/main`, were explicitly user-approved; Slice 2 is **uncommitted and unpushed**). Waves 3 (`A-*`) and 4 (`R-*`) are not authorized. Pause after every slice until the user says `next`.

## Baseline checkpoint and last green gates

- Wave 1 checkpoint commit: `43b8e25f35a9ea82bfa55c4e33b5a91acdab53ad` (parent `dad52834bea6ad8e641aea99f64abf5b7b4dc582`, branch `main`).
- Slice 1 checkpoint commit: `dbfb6baec764b6afc4cbac87fbb19566026910e7` (`dbfb6ba`, parent `43b8e25`, branch `main`), committed and pushed to `origin/main` under explicit user approval. Local `main` and `origin/main` both point to `dbfb6ba` (`## main...origin/main`, 0 ahead / 0 behind). Slice 2 changes sit **uncommitted** in the working tree on top of `dbfb6ba`.
- Last green gates (Slice 2, run on the exact final working tree over `dbfb6ba`):
  - `gofmt -l internal tests cmd` from `backend/`: exit 0, **no output**.
  - `go build ./...` from `backend/`: exit 0.
  - `go vet ./...` from `backend/`: exit 0.
  - `go test ./...` from `backend/`: exit 0 — `ok  	apex/backend/internal/contracts	(cached)`, `ok  	apex/backend/tests	80.515s`, all other listed packages `[no test files]`.
  - `npm test` from `apps/candidate-web`: exit 0 — `Test Files  5 passed (5)`, `Tests  28 passed (28)` (vitest 5.1.2).
  - `npm run typecheck` from `apps/candidate-web`: exit 0 — `tsc --noEmit` clean.

## Progress summary

- Wave 2 slice completion: **2/6 slices complete (33.3%)**. Slice 1 committed as `dbfb6ba` (pushed per explicit approval); Slice 2 gates green and **uncommitted/unpushed**; paused for `next`.
- External gates unchanged and non-blocking for synthetic work: privacy checklist **10/10 OPEN**, Mnara §27 **12/12 OPEN**, real SEB kiosk lockdown **EXTERNAL**, Q1 hardware power-cut durability **EXTERNAL**, Q2 camera-disconnect detection **Unproven / EXTERNAL**, L-07 physical power/firmware/UPS validation **EXTERNAL**. `OFFLINE` in health projections means device-credential contact freshness only (landed in Slice 4).

## Six-slice plan and status

| Slice | Scope (L-items) | Main deliverables | Proof gates | Status |
| --- | --- | --- | --- | --- |
| 1 | Sitting state machine, staff lifecycle routes, time grants, shared tx helpers, candidate write gates (part of L-01, L-05, L-03 schema/bump base) | 11 edge DDL tables + shared `submission_revisions` on edge+central (edge 11→22 user tables, central 10→11), `PRAGMA foreign_keys=1` assert; `outboxTx` + `outbox_index` and `quarantineTx` insert-gated outbox; `bumpMutationTx`; `transitionSittingTx`, `provisionSittingTx`; `Pause`/`Resume`/`Terminate`/`Cancel`/`Activate`/`Expire` + `GrantTimeByStaff`; 7 HTTP routes (`/pause`, `/resume`, `/terminate`, `/cancel`, `/activate`, `/expire`, `/time-grant`); `IngestAnswers`/`Submit`/`Transfer` state & deadline gates; strict `decodeStrict`/`readReasonBody`; `backend/tests/lifecycle_test.go`. Staff `/finalize` HTTP route and receipt revisions land in Slice 2. | `gofmt`, `go build ./...`, `go vet ./...`, `go test ./...` from `backend/`; 27-file SHA-256 snapshot unchanged | COMPLETE (`dbfb6ba`, pushed per explicit approval) |
| 2 | Versioned receipts, staff finalize, deadline worker, `security_test.go:469` approved edit (L-02) | `Receipt.Revision` + schema `revision` + TS `revision?: number` + 2 appended contract cases (38→40); `commitSubmission` refactor + `submission_revisions`; `FinalizeByStaff` + `POST /api/v1/edge/sittings/{id}/finalize`; `ProcessDueDeadlines` + `-deadline-interval` default 1s + `edge/deadline.go`; only `security_test.go:469` `"TIME_EXPIRED"`→`"SUBMITTED"` edit; central `applyItem` receipt revision compatibility (§2.5b `case "receipt"`) | `gofmt`, `go build/vet/test` from `backend/`; `npm test` + `npm run typecheck`; 40 contract cases with first 38 unchanged; snapshot diff showing 24 unchanged + exactly 3 approved changes | COMPLETE (uncommitted, paused for `next`) |
| 3 | Late-arrival review, central minimal compatibility, TS journal review handling (L-04) | Review methods/routes + `review_decisions` + `refreshReceiptTx` + `receiptChanged` in `IngestAnswers`; minimal central `computeAnswerHashes` sitting-ID SQL union only; TS `DurableJournal` `review_pending_seqs?: number[]`; `apps/candidate-web/test/journal-review.test.ts` | Go build/vet/test green; `npm test` + `npm run typecheck`; all prior TS tests byte-identical; existing Go tests byte-identical | PENDING |
| 4 | Health/sync projections plus close/purge and scope refinement (L-03, rest of L-05) | `touchConnectionTx` and connection/sync hooks; `RecordSyncAck` revision watermarks + conflict rows + `DeriveConnection`/`deriveSyncTx`; `/healthz` 4 keys unchanged; sitting health (14 keys), session status (4 top keys, 9 entry keys, pre-seeded state/connection/sync counts) GETs; candidate sync stays 8 top-level keys; central `/inspect` stays 4 count keys; `OperatorClose`/`PurgeClosedSession` close/purge gates and `checkStaffSessionScopeTx` post-purge guard; `backend/tests/health_test.go` | Go build/vet/test green; exact key-count checks in `health_test.go`; all prior Go tests byte-identical | PENDING |
| 5 | Synthetic-only retention and holds (L-06) | Operator-only explicit `RunRetention`, `SetRetentionHold`/`ReleaseRetentionHold` and operator HTTP routes; `ValidateRetentionPolicy` 403 when `SyntheticOnly != true` before 400 checks; MOCK-only, closed-session-only, hold-aware, all-or-nothing, fixed action order, 17-key `rows_affected` and 10-key report; `retention_runs` audit; never `staff_audit`/central/`LIVE`; `backend/tests/retention_test.go` (no `t.Parallel()`, no `t.Run`, no `time.Sleep`) | Go build/vet/test green; retention report shape and all-or-nothing checks; `RunRetention` never auto-runs; privacy item 6 description-only note (all 10 Status cells and line 3 stay `OPEN`) | PENDING |
| 6 | Offline verified backup/restore (L-07) | `backend/internal/backup` (imports only `store` + `contracts` + stdlib) + CLI flags only (no HTTP); `VACUUM INTO` on dedicated `*sql.Conn`, manifest `<finalPath>.manifest.json` (exact fields), read-only verification DSN, fresh `.restore-partial`, migrate/checkpoint, close handles then rename; restore report exact fields; `backend/tests/backup_test.go` | Go build/vet/test green; abrupt `os.Exit(1)` durability/WAL and `SQLITE_FULL` rollback checks; physical hardware validation stays EXTERNAL | PENDING |

## Proof commands

Run from repository root unless noted:

```powershell
# Backend (from backend/)
Set-Location backend
gofmt -l internal tests cmd
go build ./...
go vet ./...
go test ./...

# Candidate web (from apps/candidate-web, when TS/schema/contracts change)
Set-Location apps/candidate-web
npm test
npm run typecheck
```

Protected-file integrity check: compare SHA-256 of every file in `C:\Users\elija\AppData\Local\Temp\opencode\wave2_pre_snapshot\sha256.json` (`sha256` map, exactly **27** keys: 5 TS test files, 4 pre-existing Go test files, 15 schema JSONs, `contract-cases.json`, `docs/privacy/checklist.md`, `docs/outreach/mnara-survey-email.txt`) against its recorded pre-Wave-2 hash. After Slice 2 the expected classification is **24 unchanged + exactly 3 approved differences** (`backend/tests/security_test.go` line 469 only; `contracts/fixtures/v1/contract-cases.json` first 38 cases unchanged + 2 appended receipt cases; `contracts/schemas/v1/definitions.schema.json` `$defs.receipt.properties.revision` only), **0 missing, 0 unexpected**. Production files changed intentionally in Slices 1–2 are outside those 27 keys and are audited via `git diff HEAD` (`dbfb6ba`) / `git diff 43b8e25`. `sha256.json` records only hashes (no file copies), but Slice 1 commit `dbfb6ba` committed the exact pre-Slice-2 baseline: `git show HEAD:<path>` SHA-256 for all 3 changed protected files equals their snapshot hash.

## Standing invariants (all slices)

- No `git checkout --`, `git restore`, `git clean`, or worktrees. No commits or pushes without fresh explicit user approval: Slice 1 commit `dbfb6ba` (and push to `origin/main`) was an explicit user-approved checkpoint; Slice 2 must remain uncommitted/unpushed unless the user explicitly approves a commit/push.
- Existing Go tests byte-identical except the single approved `security_test.go:469` edit in Slice 2. Existing TS tests byte-identical.
- New Go tests only in `lifecycle_test.go`, `health_test.go`, `retention_test.go`, `backup_test.go` under top-level `TestL01...`–`TestL07...` with zero `t.Run` and zero `time.Sleep`. New TS tests only in `apps/candidate-web/test/journal-review.test.ts`.
- No edits to ADRs `014`–`017` or `docs/outreach/mnara-survey-email.txt` (SHA-256 `4a0867bc45949c343d6ed780ccb14e243973676c0c30cbad7a8f497b04d76f87`).
- Privacy checklist: all 10 Status cells `OPEN` and line 3 `OPEN` (only item 6 description cell may note the synthetic mechanism in Slice 5). Mnara §27: all 12 unknowns `OPEN`.
- Never claim real SEB, Q1, camera-disconnect (Q2), or physical power-loss proof from synthetic tests.

## Changed-files log and slice verification results

### Slice 1 - COMPLETE (commit `dbfb6ba`, pushed under explicit user approval)

- Production files: `backend/internal/store/sqlite.go`, `backend/internal/domain/service.go`, `backend/internal/domain/lifecycle.go` (new), `backend/internal/domain/finalization.go` (new, `GrantTimeByStaff` only), `backend/internal/edge/server.go`.
- New test file: `backend/tests/lifecycle_test.go` (`TestL01*`, `TestL05*`; no `t.Run`, no `time.Sleep`).
- Doc file: `docs/delivery-board.md`.
- Gates (`backend/`): `gofmt -l internal tests cmd` clean; `go build ./...` pass; `go vet ./...` pass; `go test ./...` pass (`ok apex/backend/tests 41.586s`, other packages ok/cached/no test files).
- Hash/protection check: 27-file pre-Wave-2 snapshot `HASH_OK (27/27 unchanged)` (`C:\Users\elija\AppData\Local\Temp\opencode\wave2_pre_snapshot\sha256.json`, `sha256` map). `backend/tests/security_test.go` unchanged (Slice 2 line 469 edit not made).
- Compatibility note (explicit, no locked test edited): spec text asked to reject transfer for all terminal states, but locked Wave 1 `TestS02SittingStateRequiresBoundCredential` transfers a `SUBMITTED` sitting for credential rotation. Slice 1 blocks transfer only for hard-terminal `TERMINATED|CANCELLED` and allows `SUBMITTED|TIME_EXPIRED` so existing tests remain byte-identical. Needs reconciliation decision in Slice 2/spec follow-up.
- Post-slice reconciliation: after the Slice 1 log above was written, the user explicitly approved committing Slice 1 as `dbfb6baec764b6afc4cbac87fbb19566026910e7` (parent `43b8e25`) and pushing it to `origin/main`. Slice 2 left that `Transfer` rule unchanged.

### Slice 2 - COMPLETE (uncommitted, paused for `next`)

- Scope delivered (L-02 + approved contract/TS lockstep + §2.5b central receipt compatibility only): versioned receipts (`revision` starting at 1, `getReceipt` `COALESCE(MAX(revision), 1)`), single shared `commitSubmission` implementation in `finalization.go` writing `submissions`, `submission_revisions` rev 1, `SUBMITTED` transition via `transitionSittingTx`, receipt `outbox` (`receipt:<submission_id>` with `revision:1`), and one `bumpMutationTx` with 0 `staff_audit` inside `commitSubmission`; `FinalizeByStaff` (invigilator/operator, non-blank trimmed reason `<= 2000` runes, closed-session `409 SESSION_CLOSED`, idempotent `SUBMITTED` replay with 0 new rows, one `staff_audit` `finalize_sitting` on first finalize); domain-only `Finalize` (`actor_type="system"`, `actor_id="edge-finalize"`, `cause="domain_finalize"`, verbatim `submission_revisions.reason` including blank, `sitting_transitions.reason` fallback `"domain finalize"` only when trimmed reason is blank, 0 `staff_audit`, no HTTP route); `ProcessDueDeadlines` + `DeadlineSweepReport` (per-sitting tx, `rows` closed before `BeginTx`, closed-session skip, instant `time.Time` comparison, fail-closed malformed timestamps rolling back that sitting, `FinalizeDelay` support, explicit `/expire` `NULL` `auto_finalize_at` never auto-finalized, `ACTIVE/SUSPENDED -> TIME_EXPIRED -> SUBMITTED` in one tx when `FinalizeDelay == 0`); `StartDeadlineWorker` in `backend/internal/edge/deadline.go` (`interval <= 0` returns closed channel with no goroutine/catch-up, synchronous startup catch-up returning `(nil, err)` on failure, ticker loop logging via `slog.Warn`, closes `done` on `ctx` cancel; `edge.New` never starts it); `cmd/edge` `-deadline-interval` default `1s`, `main()` → `os.Exit(run())` wrapper so all defers run, `"deadline worker startup failed"` fatal log returning 1, and deferred `cancelSweep(); <-done` registered after `defer srv.Close()` so LIFO stops the worker before closing DB. `GrantTimeByStaff` (invigilator-only, `1..3600` bounds, `max(now, deadline) + extend`, `time_grants` + `staff_audit` rows, 0 transitions/meta/mutation changes) carried forward from Slice 1 and covered by `TestL02` bounds/meta tests.

- Changed files for Slice 2 (working tree vs `HEAD` = `dbfb6ba`, all **uncommitted**):
  - Production Go (numstat vs `dbfb6ba`): `backend/internal/domain/finalization.go` (`+251/-0`, pure append of L-02 code to Slice 1's `GrantTimeByStaff` file), `backend/internal/domain/service.go` (`+13/-59`), `backend/internal/central/server.go` (`+50/-5`), `backend/internal/edge/server.go` (`+21/-0`), `backend/cmd/edge/main.go` (`+21/-4`), plus new untracked `backend/internal/edge/deadline.go`.
  - Contract/Go/TS lockstep: `backend/internal/contracts/types.go` (`Revision int64 \`json:"revision,omitempty"\`` on `Receipt`), `contracts/schemas/v1/definitions.schema.json` (`"revision": { "type": "integer", "minimum": 1 }` in `$defs.receipt.properties` only), `contracts/fixtures/v1/contract-cases.json` (+12/-0 lines, pure LF), `contracts/README.md` (40 cases = 38 baseline + 2 receipt `revision` cases; optional `revision >= 1`), `apps/candidate-web/src/contracts.ts` (`revision?: number;` on `Receipt`). `backend/internal/store/sqlite.go` untouched (no new migrations in Slice 2).
  - Tests: `backend/tests/security_test.go` (exactly line 469 `"TIME_EXPIRED"` → `"SUBMITTED"`, `1` add / `1` del) and `backend/tests/lifecycle_test.go` (11 new top-level `TestL02...` tests + L-02 helpers, zero `t.Run`, zero `time.Sleep`; all Slice 1 `TestL01*`/`TestL05*` content byte-untouched).
  - Doc: `docs/delivery-board.md`.
  - Untouched verified: `backend/internal/contracts/hash.go`, `contracts/fixtures/v1/answer-hash.json`, `apps/candidate-web/src/journal.ts`, all 5 existing TS test files, all 4 other Go test files, the other 14 schema files, all ADRs `014`–`017`, `docs/outreach/mnara-survey-email.txt` (SHA-256 `4a0867bc45949c343d6ed780ccb14e243973676c0c30cbad7a8f497b04d76f87` unchanged), `docs/outreach/mnara-survey.md`, `docs/privacy/checklist.md` (SHA-256 unchanged vs snapshot).

- Exact gates run on final working tree (all exit 0):
  - Workdir `C:\HOME\apex\backend`:
    - `gofmt -l internal tests cmd` → no output, exit 0.
    - `go build ./...` → no output, exit 0.
    - `go vet ./...` → no output, exit 0.
    - `go test ./...` → exit 0:
      ```text
      ?   	apex/backend/cmd/central	[no test files]
      ?   	apex/backend/cmd/edge	[no test files]
      ?   	apex/backend/internal/central	[no test files]
      ok  	apex/backend/internal/contracts	(cached)
      ?   	apex/backend/internal/deviceauth	[no test files]
      ?   	apex/backend/internal/domain	[no test files]
      ?   	apex/backend/internal/edge	[no test files]
      ?   	apex/backend/internal/logsafe	[no test files]
      ?   	apex/backend/internal/store	[no test files]
      ok  	apex/backend/tests	80.515s
      ```
  - Workdir `C:\HOME\apex\apps\candidate-web`:
    - `npm test` → exit 0: `Test Files  5 passed (5)`, `Tests  28 passed (28)` (duration 2.95s).
    - `npm run typecheck` → exit 0 (`tsc --noEmit`, clean).

- Hash / snapshot / contract / locked-doc verification results:
  - Pre-Wave-2 snapshot `C:\Users\elija\AppData\Local\Temp\opencode\wave2_pre_snapshot\sha256.json` (`sha256` map, **27** keys, `wave1_commit` = `43b8e25f...`): **24/27 hashes match snapshot (unchanged)**, **3/27 differ — exactly the 3 approved files**, **0 missing, 0 unexpected**:
    - 24 unchanged = all 5 `apps/candidate-web/test/*.ts` files; 3 other pre-existing Go test files (`durability_test.go`, `harness_test.go`, `regression_test.go`); 14 non-`definitions` schema JSONs (including `receipt.schema.json`); `docs/outreach/mnara-survey-email.txt`; `docs/privacy/checklist.md`.
    - Changed #1 `backend/tests/security_test.go`: `HEAD` blob SHA-256 equals snapshot hash `cbcab2de...`; `git diff HEAD` has `1` add / `1` del — only line 469 `decode[contracts.SittingSyncState](t, b).State != "TIME_EXPIRED"` → `!= "SUBMITTED"`. No line-ending or other line changes.
    - Changed #2 `contracts/fixtures/v1/contract-cases.json`: `HEAD` blob SHA-256 equals snapshot hash `ac37a515...`; diff is `+12/-0` pure tail append. Exactly **40** cases; first **38** cases (and `description`/`constants`) deep-equal to snapshot/`HEAD` baseline. Appended case 38 name `"receipt accepts optional revision >= 1"` (`schema: "receipt"`, `valid: true`, exact clone of `"receipt valid"` `data` plus `"revision": 2`), case 39 name `"receipt rejects revision zero"` (`valid: false`, `"revision": 0`). File is pure LF (0 CRLF, trailing newline present). Executed and passed by both Go `contracts_test.go` and TS `contracts.test.ts` (unedited).
    - Changed #3 `contracts/schemas/v1/definitions.schema.json`: `HEAD` blob SHA-256 equals snapshot hash `0e757a00...`; diff adds only `"revision": { "type": "integer", "minimum": 1 }` to `$defs.receipt.properties`. Exact schema object `{"type": "integer", "minimum": 1}` (no `maximum`); `revision` not in `required` (`required` = original 7 fields); `$defs.receipt.additionalProperties` still `false`. Verified across all **15** schema files: exactly 15 files present, other 14 byte-identical to snapshot/`HEAD`, every `additionalProperties` value and every `enum` array identical to baseline. Go `Receipt` `json:"revision,omitempty"` and TS `revision?: number` match lockstep.
  - New Go test discipline: `backend/tests/lifecycle_test.go` has **11** top-level `TestL02...` functions (`TestL02StaffFinalizeRouteReceiptAndAudit`, `TestL02StaffFinalizeAuthReasonAndStateGates`, `TestL02FinalizeInconsistentStateAndClosedSession`, `TestL02DomainFinalizeVerbatimReasonAndReplay`, `TestL02CandidateSubmitReceiptRevisionAndCentralParity`, `TestL02ReceiptStatusReflectsPendingAnswerQuarantine`, `TestL02ProcessDueDeadlinesTransitionsMetaAndInstantCompare`, `TestL02ProcessDueDeadlinesFailClosedMalformedTimestamps`, `TestL02GrantTimeBoundsAndMetaPreservation`, `TestL02StartDeadlineWorkerLifecycle`, `TestL02CentralReceiptRevisionCompatibility`); whole file contains **0** `t.Run` and **0** `time.Sleep` (worker tests use bounded `select`+`time.After`, `context.WithTimeout`, tickers, and bounded polling only). New tests cover staff route/auth/reason/state gates, cross-tenant staff 403, closed session 409, replay/inconsistent `SUBMITTED`, domain `Finalize` verbatim/blank reason semantics, candidate `Submit` parity/replay, `AWAITING_REVIEW` from pending answer quarantine, deadline sweep instant comparison/meta preservation/`FinalizeDelay`/NULL `auto_finalize_at` non-defaulting/fail-closed rollback, time-grant bounds/meta preservation, worker disabled/startup-error/catch-up/ticker/cancel lifecycle, and central revision compatibility (omitted rev, identity mismatch, same-rev conflict, higher-rev update+history, stale lower-rev accepted no-op, skip-ahead, `submission_id` collision, invalid `0`/`-1`/`1.5`/`"1"`/`null` → `invalid_payload` + quarantine, mixed-batch `SyncAck` 1:1 accounting and sibling isolation).
  - Privacy / outreach / ADR locks: ADRs `014`–`017` byte-unchanged (`git status` clean under `docs/` before this board edit and still clean for all files other than `docs/delivery-board.md`); `docs/privacy/checklist.md` line 3 `Status: **OPEN — ...**` and all 10 item Status cells start with `OPEN` (10/10 OPEN); `docs/outreach/mnara-survey.md` §27 tracker has all 12 unknowns `**OPEN**` (12/12 OPEN); survey email byte-unchanged and unsent by agent.

- Route deviation (explicit, locked test preserved):
  - Spec §2.3 item 5 (role matrix line 171) wrote `POST /api/v1/sittings/{id}/finalize`, but locked Wave 1 `TestS06StaffRolesSecretsAndAuditSurvivesPurge` at `backend/tests/security_test.go:1992-1998` asserts `POST /api/v1/sittings/{id}/finalize` returns **404** and creates **0** `submissions` rows, and that test may not be edited beyond line 469.
  - Staff finalize is therefore registered at **`POST /api/v1/edge/sittings/{id}/finalize`** (already the path named in this board's Slice 2 row, and consistent with `/api/v1/edge/...` staff edge routes). `/api/v1/sittings/{id}/finalize` is left unregistered and returns **404** with 0 submissions — verified both by locked `security_test.go:1992-1998` and by `TestL02StaffFinalizeRouteReceiptAndAudit` (`lifecycle_test.go:390-398`). Domain `Finalize` also remains never bound to HTTP.

- Central compatibility note (§2.5b scope split):
  - Landed in Slice 2 (`backend/internal/central/server.go`, `case "receipt"` only; `applyItem` signature, `Apply` flow, `sync_dedup` insert-after-apply order, and per-`outbox_id` `SyncAck` accounting unchanged): omitted `revision` → effective rev 1 (`dedup_key = "receipt:<submission_id>"`); `rRev != 1` → `dedup_key = "receipt:<submission_id>:<rRev>"`. On existing row: identity check `submission_id`, `sitting_id`, `epoch`, `submitted_at` must all match else `content_conflict`; `rRev == exRev` accepts identical `(final_seq, answer_hash, status)` with 0 writes and returns `content_conflict` on tuple mismatch; `rRev > exRev` updates only mutable `final_seq`/`answer_hash`/`status` (preserving `submission_id`, `epoch`, `submitted_at`) and inserts `submission_revisions` with `cause='central_sync'`, `actor_id='central-sync'`, `reason=''` (`ON CONFLICT (submission_id, revision) DO NOTHING`); `rRev < exRev` stale out-of-order revision returns accepted `""` with **0** state/history/quarantine writes so edge drains the outbox item without false conflict. On no row for `r.SittingID`: `submission_id` collision on another sitting → `content_conflict` (0 inserts); otherwise insert `submissions` + `submission_revisions` at `rRev` (`central_sync` / `central-sync` / `''`). Central receipt apply never touches `sittings` (central has no `sittings` table) and writes no `events`. Explicit `revision` `0`, `-1`, `1.5`, `"1"`, or `null` fails schema `DecodeJSON` → `invalid_payload` with central quarantine `record_type = "submission"`, 0 domain writes; omitted `revision` stays valid for Wave 1 clients.
  - Deferred to **Slice 3** (per six-slice board plan): `refreshReceiptTx` + `IngestAnswers` late-arrival receipt refresh hook, review queue/detail/decision domain methods and `/api/v1/review/...` + `/api/v1/quarantine/...` routes, central `case "quarantine_record"` monotonic disposition lattice and `computeAnswerHashes` `SELECT sitting_id FROM answer_ops UNION SELECT sitting_id FROM submissions` SQL (both untouched in Slice 2), TS `DurableJournal` `review_pending_seqs` in `journal.ts` (untouched in Slice 2) and `apps/candidate-web/test/journal-review.test.ts` (not created). `RecordSyncAck` revision watermarks/conflict rows and health projections remain Slice 4 per board plan.

- Non-claims: all evidence above is synthetic/local software-level proof only. Privacy checklist 10/10 `OPEN`, Mnara §27 12/12 `OPEN` (email unsent), real SEB kiosk **EXTERNAL**, Q1 physical power-loss **EXTERNAL**, Q2 camera-disconnect **Unproven / EXTERNAL**, L-07 physical power/firmware/UPS validation **EXTERNAL**.

## Pause rule

After each slice's gates and hash checks pass, update this board with exact commands, results, changed files, and recomputed percentage, report to the user, and **stop** until the user says `next`.
