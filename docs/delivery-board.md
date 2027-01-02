# APEX Delivery Board — Wave 2 (L-01–L-07)

Scope: **synthetic/local only**, branch `main`. Commits and pushes happen only with explicit user approval (the Wave 1 commit `43b8e25`, Slice 1 commit `dbfb6ba`, Slice 2 commit `6f3931c`, and Slice 3 commit `67f5eca`, including pushing `main` to `origin/main`, were each explicitly user-approved; Slice 4 is **uncommitted and unpushed**). Waves 3 (`A-*`) and 4 (`R-*`) are not authorized. Pause after every slice until the user says `next`.

## Baseline checkpoint and last green gates

- Wave 1 checkpoint commit: `43b8e25f35a9ea82bfa55c4e33b5a91acdab53ad` (parent `dad52834bea6ad8e641aea99f64abf5b7b4dc582`, branch `main`).
- Slice 1 checkpoint commit: `dbfb6baec764b6afc4cbac87fbb19566026910e7` (`dbfb6ba`, parent `43b8e25`, branch `main`), committed and pushed to `origin/main` under explicit user approval.
- Slice 2 checkpoint commit: `6f3931cf335b588cd4230fb231718a9ad207a960` (`6f3931c`, parent `dbfb6ba`, branch `main`), committed and pushed to `origin/main` under explicit user approval.
- Slice 3 checkpoint commit: `67f5eca1e5c718612797e88fca10c1b96a11c96b` (`67f5eca`, parent `6f3931c`, branch `main`), committed and pushed to `origin/main` under explicit user approval. Local `main` and `origin/main` both point to `67f5eca` (`main...origin/main` = `0` ahead / `0` behind at the Slice 4 gate run). Slice 4 changes sit **uncommitted** in the working tree on top of `67f5eca`.
- Last green gates (Slice 4, run on the exact final working tree over `67f5eca`):
  - `gofmt -w tests/health_test.go` from `backend/`: exit 0, **no output**.
  - `gofmt -l internal tests cmd` from `backend/`: exit 0, **no output**.
  - `go build ./...` from `backend/`: exit 0, **no output**.
  - `go vet ./...` from `backend/`: exit 0, **no output**.
  - `go test ./...` from `backend/`: exit 0 — `?   	apex/backend/cmd/central	[no test files]`, `?   	apex/backend/cmd/edge	[no test files]`, `?   	apex/backend/internal/central	[no test files]`, `ok  	apex/backend/internal/contracts	(cached)`, `?   	apex/backend/internal/deviceauth	[no test files]`, `?   	apex/backend/internal/domain	[no test files]`, `?   	apex/backend/internal/edge	[no test files]`, `?   	apex/backend/internal/logsafe	[no test files]`, `?   	apex/backend/internal/store	[no test files]`, `ok  	apex/backend/tests	91.750s`.

## Progress summary

- Wave 2 slice completion: **4/6 slices complete (66.7%)**. Slices 1–3 committed as `dbfb6ba`, `6f3931c`, and `67f5eca` (all pushed per explicit approval); Slice 4 gates green and **uncommitted/unpushed**; paused for `next`.
- External gates unchanged and non-blocking for synthetic work: privacy checklist **10/10 OPEN**, Mnara §27 **12/12 OPEN**, real SEB kiosk lockdown **EXTERNAL**, Q1 hardware power-cut durability **EXTERNAL**, Q2 camera-disconnect detection **Unproven / EXTERNAL**, L-07 physical power/firmware/UPS validation **EXTERNAL**. `OFFLINE` in health projections means device-credential contact freshness only (landed in Slice 4).

## Six-slice plan and status

| Slice | Scope (L-items) | Main deliverables | Proof gates | Status |
| --- | --- | --- | --- | --- |
| 1 | Sitting state machine, staff lifecycle routes, time grants, shared tx helpers, candidate write gates (part of L-01, L-05, L-03 schema/bump base) | 11 edge DDL tables + shared `submission_revisions` on edge+central (edge 11→22 user tables, central 10→11), `PRAGMA foreign_keys=1` assert; `outboxTx` + `outbox_index` and `quarantineTx` insert-gated outbox; `bumpMutationTx`; `transitionSittingTx`, `provisionSittingTx`; `Pause`/`Resume`/`Terminate`/`Cancel`/`Activate`/`Expire` + `GrantTimeByStaff`; 7 HTTP routes (`/pause`, `/resume`, `/terminate`, `/cancel`, `/activate`, `/expire`, `/time-grant`); `IngestAnswers`/`Submit`/`Transfer` state & deadline gates; strict `decodeStrict`/`readReasonBody`; `backend/tests/lifecycle_test.go`. Staff `/finalize` HTTP route and receipt revisions land in Slice 2. | `gofmt`, `go build ./...`, `go vet ./...`, `go test ./...` from `backend/`; 27-file SHA-256 snapshot unchanged | COMPLETE (`dbfb6ba`, pushed per explicit approval) |
| 2 | Versioned receipts, staff finalize, deadline worker, `security_test.go:469` approved edit (L-02) | `Receipt.Revision` + schema `revision` + TS `revision?: number` + 2 appended contract cases (38→40); `commitSubmission` refactor + `submission_revisions`; `FinalizeByStaff` + `POST /api/v1/edge/sittings/{id}/finalize`; `ProcessDueDeadlines` + `-deadline-interval` default 1s + `edge/deadline.go`; only `security_test.go:469` `"TIME_EXPIRED"`→`"SUBMITTED"` edit; central `applyItem` receipt revision compatibility (§2.5b `case "receipt"`) | `gofmt`, `go build/vet/test` from `backend/`; `npm test` + `npm run typecheck`; 40 contract cases with first 38 unchanged; snapshot diff showing 24 unchanged + exactly 3 approved changes | COMPLETE (`6f3931c`, pushed per explicit approval) |
| 3 | Late-arrival review, central minimal compatibility, TS journal review handling (L-04) | Review domain methods (`ListReviewQueue`/`GetQuarantineDetail`/`DecideQuarantine` in `domain/review.go`) + `review_decisions` + `refreshReceiptTx` + `IngestAnswers` late-arrival `receiptChanged` + 3 staff HTTP routes; central §2.5b monotonic `quarantine_record` disposition lattice **and** `computeAnswerHashes` `answer_ops UNION submissions` SQL (board row shorthand “union only” was non-exhaustive); TS `DurableJournal` `review_pending_seqs?: number[]`; `apps/candidate-web/test/journal-review.test.ts` | Go build/vet/test green; `npm test` + `npm run typecheck`; all prior TS tests byte-identical; existing Go tests byte-identical (`lifecycle_test.go` append-only) | COMPLETE (uncommitted, paused for `next`) |
| 4 | Health/sync projections plus close/purge and scope refinement (L-03, rest of L-05) | `touchConnectionTx` and connection/sync hooks; `RecordSyncAck` revision watermarks + conflict rows + `DeriveConnection`/`deriveSyncTx`; `/healthz` 4 keys unchanged; sitting health (14 keys), session status (4 top keys, 9 entry keys, pre-seeded state/connection/sync counts) GETs; candidate sync stays 8 top-level keys; central `/inspect` stays 4 count keys; `OperatorClose`/`PurgeClosedSession` close/purge gates and `checkStaffSessionScopeTx` post-purge guard; `backend/tests/health_test.go` | Go build/vet/test green; exact key-count checks in `health_test.go`; all prior Go tests byte-identical; 27-file snapshot 24 unchanged + 3 approved Slice 2 changes + 0 missing | COMPLETE (uncommitted, paused for `next`) |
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

Protected-file integrity check: compare SHA-256 of every file in `C:\Users\elija\AppData\Local\Temp\opencode\wave2_pre_snapshot\sha256.json` (`sha256` map, exactly **27** keys: 5 TS test files, 4 pre-existing Go test files, 15 schema JSONs, `contract-cases.json`, `docs/privacy/checklist.md`, `docs/outreach/mnara-survey-email.txt`) against its recorded pre-Wave-2 hash. After Slice 2 and after Slice 3 the expected classification vs the pre-Wave-2 snapshot is **24 unchanged + exactly 3 approved differences** (`backend/tests/security_test.go` line 469 only; `contracts/fixtures/v1/contract-cases.json` first 38 cases unchanged + 2 appended receipt cases; `contracts/schemas/v1/definitions.schema.json` `$defs.receipt.properties.revision` only), **0 missing, 0 unexpected**; because Slice 2 is now committed in `HEAD` (`6f3931c`), `git diff HEAD` across **all 27** protected files is **empty** (0 uncommitted protected-file changes). Production source files changed intentionally in Slices 1–3 and append-only/new test files (`backend/tests/lifecycle_test.go`, `apps/candidate-web/src/journal.ts`, `apps/candidate-web/test/journal-review.test.ts`, `backend/internal/domain/review.go`) are outside those 27 keys and are audited via `git diff HEAD` / `git status`.

## Standing invariants (all slices)

- No `git checkout --`, `git restore`, `git clean`, or worktrees. No commits or pushes without fresh explicit user approval: Slice 1 commit `dbfb6ba`, Slice 2 commit `6f3931c`, and Slice 3 commit `67f5eca` (and pushes to `origin/main`) were explicit user-approved checkpoints; **Slice 4 must remain uncommitted/unpushed** unless the user explicitly approves a commit/push.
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

### Slice 2 - COMPLETE (commit `6f3931c`, pushed under explicit user approval)

- Scope delivered (L-02 + approved contract/TS lockstep + §2.5b central receipt compatibility only): versioned receipts (`revision` starting at 1, `getReceipt` `COALESCE(MAX(revision), 1)`), single shared `commitSubmission` implementation in `finalization.go` writing `submissions`, `submission_revisions` rev 1, `SUBMITTED` transition via `transitionSittingTx`, receipt `outbox` (`receipt:<submission_id>` with `revision:1`), and one `bumpMutationTx` with 0 `staff_audit` inside `commitSubmission`; `FinalizeByStaff` (invigilator/operator, non-blank trimmed reason `<= 2000` runes, closed-session `409 SESSION_CLOSED`, idempotent `SUBMITTED` replay with 0 new rows, one `staff_audit` `finalize_sitting` on first finalize); domain-only `Finalize` (`actor_type="system"`, `actor_id="edge-finalize"`, `cause="domain_finalize"`, verbatim `submission_revisions.reason` including blank, `sitting_transitions.reason` fallback `"domain finalize"` only when trimmed reason is blank, 0 `staff_audit`, no HTTP route); `ProcessDueDeadlines` + `DeadlineSweepReport` (per-sitting tx, `rows` closed before `BeginTx`, closed-session skip, instant `time.Time` comparison, fail-closed malformed timestamps rolling back that sitting, `FinalizeDelay` support, explicit `/expire` `NULL` `auto_finalize_at` never auto-finalized, `ACTIVE/SUSPENDED -> TIME_EXPIRED -> SUBMITTED` in one tx when `FinalizeDelay == 0`); `StartDeadlineWorker` in `backend/internal/edge/deadline.go` (`interval <= 0` returns closed channel with no goroutine/catch-up, synchronous startup catch-up returning `(nil, err)` on failure, ticker loop logging via `slog.Warn`, closes `done` on `ctx` cancel; `edge.New` never starts it); `cmd/edge` `-deadline-interval` default `1s`, `main()` → `os.Exit(run())` wrapper so all defers run, `"deadline worker startup failed"` fatal log returning 1, and deferred `cancelSweep(); <-done` registered after `defer srv.Close()` so LIFO stops the worker before closing DB. `GrantTimeByStaff` (invigilator-only, `1..3600` bounds, `max(now, deadline) + extend`, `time_grants` + `staff_audit` rows, 0 transitions/meta/mutation changes) carried forward from Slice 1 and covered by `TestL02` bounds/meta tests.

- Changed files for Slice 2 (recorded pre-commit vs then-`HEAD` `dbfb6ba`; subsequently committed as `6f3931c` and pushed — see post-slice reconciliation below):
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

- Post-slice reconciliation (recorded during Slice 3): after the Slice 2 log above was written, the user explicitly approved committing Slice 2 as `6f3931cf335b588cd4230fb231718a9ad207a960` (`6f3931c`, parent `dbfb6ba`) and pushing it to `origin/main`. At Slice 3 start and end, local `main` and `origin/main` both equal `6f3931c` (`0` ahead / `0` behind); all three protected files changed in Slice 2 are committed and clean in the working tree (`git diff HEAD` empty for all 27 protected files). Slice 3 left every Slice 2 decision and test byte-unchanged and sits **uncommitted** on top of `6f3931c`. Items listed as deferred to Slice 3 in the Slice 2 central compatibility note above (`case "quarantine_record"` lattice, `computeAnswerHashes` UNION, review domain/routes, `refreshReceiptTx` + `IngestAnswers` late-arrival hook, `journal.ts` `review_pending_seqs`, `journal-review.test.ts`) are now delivered in Slice 3 below. `RecordSyncAck` revision watermarks/conflict rows and health projections remain Slice 4 scope and are untouched.

### Slice 3 - COMPLETE (`67f5eca`, pushed under explicit user approval)

- Scope delivered (L-04 + remaining §2.5b central compatibility + TS `DurableJournal` only; **no** Slice 4 health/close/purge/`RecordSyncAck` watermarks, Slice 5 retention, Slice 6 backup, Wave 3, Wave 4 retry/backoff, or new transport behavior):
  - **Edge review domain (`backend/internal/domain/review.go`, new, 525 lines):**
    - Types `ReviewDecisionInput`, `ReviewDecisionResult` (flat snake_case JSON, `Replayed` computed only, never a DB column, `promoted_epoch`/`promoted_seq` nullable `*int64`), `ReviewQueueFilter`, `ReviewQueuePage` (non-nil `Items`), `QuarantineDetail` (non-nil `Decisions` ordered `created_at ASC, decision_id ASC`, `replayed:false`).
    - `ListReviewQueue`: `verifyStaff(..., RoleInvigilator, RoleOperator)` first → pre-tx filter validation (`disposition` ∈ `{PENDING_REVIEW, ACCEPTED, REJECTED}` or `""`; `reason` ∈ exact 7 closed enum values or `""`; `record_type` ∈ exact 5 enum values or `""`; `Limit < 0`/`Offset < 0` → 400; `Limit == 0` → 100; `Limit > 500` clamped to 500) → SQL `JOIN sittings s` with institution filter from `StaffCredentials[auth.ID].InstitutionID` (global operator/DevMode token sees all institutions), optional `sitting_id`/`exam_session_id`/`disposition`/`reason`/`record_type` filters, cross-tenant list filter returns 200 `items:[]`, `total:0` (never 403 oracle), unpaginated `total` `COUNT(*)`, page `ORDER BY q.quarantined_at ASC, q.quarantine_id ASC LIMIT ? OFFSET ?` reading stored `raw_json`.
    - `GetQuarantineDetail`: `verifyStaff` first → read-only tx → missing `quarantine_id` 404 `NOT_FOUND` → `getSitting` + institution scope check (cross-tenant detail **403** `FORBIDDEN`) → stored `review_decisions` (`decisions:[]` when none; `review_decisions.quarantine_id` is `NOT NULL UNIQUE` so 0 or 1 row per item).
    - `DecideQuarantine` exact order: pre-tx validation (`uuid.Parse(DecisionID)`, `ACCEPTED`/`REJECTED`, trimmed non-blank `reason` ≤ 2000 runes → 400) → `verifyStaff` (403) → tx → load quarantine (404) → `getSitting` + `checkStaffSittingScopeTx` (cross-tenant 403 before any replay/disposition leak) → `isSessionClosedTx` (409 `SESSION_CLOSED` before replay lookup) → `decision_id` replay (all of qid/actor/decision/trimmed reason match → return stored row with `replayed:true` and stored `promoted_*`/`created_at`, **0** writes; mismatch → 409 `decision_id already used with different parameters`, 0 writes) → already-decided check (`q.Disposition != "PENDING_REVIEW"` or existing `review_decisions` row → 409 `quarantine item already decided`, 0 writes) → apply:
      - `ACCEPTED` on `answer_operation`: unmarshal `q.RawPayload` into `AnswerOperation` (bad payload / `op.SittingID != q.SittingID` → 409 `invalid quarantined answer payload`), check slot occupancy in `answer_ops` by `(sitting_id, epoch, seq)` → if occupied 409 `content conflict: answer slot already committed` with full rollback (0 writes of any kind); else insert `answer_ops` (`canonical_json(op)`, `committed_at=now`), set `promoted_epoch`/`promoted_seq` (distinct locals), enqueue `answer_operation` outbox (`answerDedupKey(op)`).
      - Non-answer `ACCEPTED` and all `REJECTED`: disposition update only — never insert `answer_ops`/`events` or item outbox of that type.
      - Update `quarantine` `disposition` + `raw_json` only (`raw_key` and `quarantined_at` untouched; `disposition` column and `raw_json.disposition` consistent); insert `review_decisions` row; enqueue `quarantine_record` outbox with updated disposition leaving older undelivered `PENDING_REVIEW` outbox rows untouched; `refreshSeqs`; `refreshReceiptTx(ctx, tx, sittingID, "review_decision", auth.ID, trimmed, now)`; `bumpMutationTx` exactly once per applied decision; `auditStaffTx` once (`action="review_decision"`, `target=q.QuarantineID`, role from scope helper); commit. `refreshReceiptTx` never calls `bumpMutationTx` itself and never creates a missing receipt.
  - **Edge `service.go` (`IngestAnswers` late-arrival hook, `+13/-1`):** tracks `insertedNewAnswerQuarantine` at all 4 `answer_operation` quarantine insert blocks (never the `event_envelope` site); after `refreshSeqs` calls `refreshReceiptTx(..., "late_arrival", "system", "late arrival answer quarantine", now)` only when `insertedNewAnswerQuarantine` is true; single `bumpMutationTx` condition `opsInsertedCount > 0 || anyNewQuarantineInserted || receiptChanged`. `quarantineTx` stored-record return and insert-gated outbox behavior from Slice 1 preserved.
  - **Edge HTTP routes (`edge/server.go`, `+82/-0`):** registered `GET /api/v1/review/queue`, `GET /api/v1/quarantine/{id}`, `POST /api/v1/quarantine/{id}/decision`, all gated by `authenticateStaff(w, r, domain.RoleInvigilator, domain.RoleOperator)`. Queue `limit`/`offset` presence-aware single-value non-empty integer parsing (400 on `limit=`, repeated `limit`, non-integer); string filters via `q.Get`; decision body via strict EOF `decodeStrict` (400 on unknown fields/trailing bytes/malformed JSON). All responses carry `Cache-Control: no-store` via shared `writeJSON`/`writeDomainError`. Locked old route `POST /api/v1/sittings/{id}/finalize` remains **unregistered → 404** (locked by `security_test.go:1992-1998` and verified in `lifecycle_test.go`); staff finalize stays only at `POST /api/v1/edge/sittings/{id}/finalize`; domain `Finalize` stays HTTP-unbound.
  - **Central §2.5b compatibility (`backend/internal/central/server.go`, `+23/-6`):**
    - `case "quarantine_record"` monotonic disposition lattice: `applyItem` signature, `Apply` flow, `sync_dedup` insert-after-apply order, and per-`outbox_id` `SyncAck` accounting unchanged. On identity match (`sitting_id`, `reason`, `record_type`, `raw_key` of `raw_payload`): same disposition → accept `""` with 0 writes; `PENDING_REVIEW → ACCEPTED|REJECTED` → update `disposition` and `raw_json` (`canonicalBytes(q)`), accept; `ACCEPTED|REJECTED → PENDING_REVIEW` (stale snapshot) → accept `""` with **0** updates so edge drains `outbox_id` without regression; terminal vs different terminal (`ACCEPTED` vs `REJECTED`) → `"content_conflict"`; identity mismatch → `"content_conflict"` unchanged. New-row insert path unchanged.
    - `computeAnswerHashes` sitting selection SQL changed from `SELECT sitting_id FROM submissions` to `SELECT sitting_id FROM answer_ops UNION SELECT sitting_id FROM submissions` (everything else byte-unchanged). Sittings with only committed `answer_ops` (no receipt) now get `answer_hashes` entries in `SyncAck` (edge `RecordSyncAck` upserts `central_hashes` as before); receipt-only/submission-only sittings still get the empty-op canonical hash. Board Slice 3 row's earlier shorthand “SQL union only” was non-exhaustive — both §2.5b central deltas belong to L-04/ADR 015 and both landed here.
  - **TS `DurableJournal` (`apps/candidate-web/src/journal.ts`, `+35/-6`):** adds `review_pending_seqs?: number[]` on `JournalSnapshot`; constructor normalizes/dedups/sorts (initializes `[]` on fresh journal); `pendingOperations()` and `buildAnswerBatch()` exclude review-pending seqs while `buildSubmitRequest().final_seq` stays max local seq; `applyAck` merges only `after_deadline` conflict seqs into sorted deduped `review_pending_seqs` and persists once iff `ack_seq` advanced or `review_pending_seqs` changed (fixes persist-only-on-`ack_seq` loss), keeps `TRANSFER_REQUIRED` and non-empty `conflicts` state rules, then holds `CONFLICT_PENDING_REVIEW` while review seqs or `AWAITING_REVIEW` receipt remain; `refreshResumeSaveState` keeps `TRANSFER_REQUIRED` sticky and settles cleared `CONFLICT_PENDING_REVIEW` to `SAVED`/`NOT_YET_RECEIVED`; `resume` clears `review_pending_seqs` on `SUBMITTED` receipt and returns `[]` with `CONFLICT_PENDING_REVIEW` iff `AWAITING_REVIEW` or non-empty review seqs (else `SAVED`) when submitted; `markSubmitted` clears seqs on `SUBMITTED` receipt and falls back to stored receipt status when called with no argument. Method signatures unchanged; no retry/backoff added.

- Changed files for Slice 3 (recorded at Slice 3 gate time vs then-`HEAD` = `6f3931c`; subsequently committed as `67f5eca` and pushed under explicit user approval):
  - New production file: `backend/internal/domain/review.go` (525 lines, untracked).
  - Modified production files (`git diff --numstat HEAD`): `backend/internal/domain/service.go` (`+13/-1`), `backend/internal/edge/server.go` (`+82/-0`), `backend/internal/central/server.go` (`+23/-6`), `apps/candidate-web/src/journal.ts` (`+35/-6`).
  - Tests: `backend/tests/lifecycle_test.go` (`+1639/-0` — pure tail append, zero pre-existing lines changed or deleted; no new imports; 6 top-level `TestL04...` functions + `l04...` helpers) and new untracked `apps/candidate-web/test/journal-review.test.ts` (249 lines, 7 `it` tests). **All 4 pre-existing Go test files (`security_test.go`, `durability_test.go`, `harness_test.go`, `regression_test.go`) and all 5 pre-existing TS test files are byte-identical to `HEAD`** (`git status`/`git diff HEAD` clean for them).
  - Doc: `docs/delivery-board.md` (only modified file under `docs/`).
  - Untouched verified: `contracts/` (`git status`/`git diff` clean — zero schema/fixture changes in Slice 3), `backend/internal/store/sqlite.go` (no new migrations; `review_decisions` DDL already shipped in Slice 1), `backend/cmd/` (no changes), ADRs `014`–`017` (`docs/decisions/014-*.md` through `017-*.md` byte-unchanged vs `HEAD`), `docs/outreach/mnara-survey-email.txt` (SHA-256 `4a0867bc45949c343d6ed780ccb14e243973676c0c30cbad7a8f497b04d76f87`, unchanged and unsent), `docs/privacy/checklist.md` (hash unchanged vs snapshot, 10/10 `OPEN`), `docs/outreach/mnara-survey.md` (unchanged vs `HEAD`, 12/12 `OPEN`).

- Exact gates run on final Slice 3 working tree (each run separately with explicit workdir, never chained with `&&`, all exit 0):
  - Workdir `C:\HOME\apex\backend`:
    - `gofmt -l internal tests cmd` → exit 0, **no output** (empty). (`gofmt -w tests/lifecycle_test.go` was run once before the gate sequence; final gate output empty.)
    - `go build ./...` → exit 0, **no output**.
    - `go vet ./...` → exit 0, **no output**.
    - `go test ./...` → exit 0, exact output:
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
      ok  	apex/backend/tests	38.256s
      ```
  - Workdir `C:\HOME\apex\apps\candidate-web`:
    - `npm test` → exit 0, exact summary (`vitest run`, vitest `v5.1.2`):
      ```text
       Test Files  6 passed (6)
            Tests  35 passed (35)
         Start at  13:56:41
         Duration  2.10s (tests 54%, import 42%, transform 2%, worker 2%)
      ```
      (28 pre-existing tests unchanged + 7 new `journal-review.test.ts` tests = 35.)
    - `npm run typecheck` → exit 0, exact output (`tsc --noEmit`, clean):
      ```text
      > @apex/candidate-web@0.1.0 typecheck
      > tsc --noEmit
      ```

- Hash / protected-snapshot / classification results:
  - Pre-Wave-2 snapshot `C:\Users\elija\AppData\Local\Temp\opencode\wave2_pre_snapshot\sha256.json` (`sha256` map, **27** keys, `wave1_commit` = `43b8e25f35a9ea82bfa55c4e33b5a91acdab53ad`): **24/27 file hashes equal snapshot**, **3/27 differ — exactly the 3 approved Slice 2 files**, **0 missing, 0 unexpected**:
    - The 3 differing files are `backend/tests/security_test.go` (approved line 469 edit only), `contracts/fixtures/v1/contract-cases.json` (38→40 appended cases), and `contracts/schemas/v1/definitions.schema.json` (`$defs.receipt.properties.revision`). All 3 were committed in `6f3931c` and have **zero uncommitted changes** — `git diff HEAD` over all 27 protected paths is empty. Slice 3 adds **no** new protected-file difference.
    - The 24 unchanged files include all 5 pre-existing TS test files, the other 3 Go test files (`durability_test.go`, `harness_test.go`, `regression_test.go`), the other 14 schema JSONs, `docs/privacy/checklist.md`, and `docs/outreach/mnara-survey-email.txt`.
  - Outside the 27-key protected set (audited via `git diff HEAD` / `git status` instead): `backend/tests/lifecycle_test.go` (pure append `+1639/-0`, zero deletions anywhere in its diff), `apps/candidate-web/src/journal.ts`, `apps/candidate-web/test/journal-review.test.ts` (new file), `backend/internal/domain/review.go` (new file), and the four modified production Go files. `backend/tests/harness_test.go` **is** inside the 27-key set and is one of the 24 hash-unchanged files.

- New Go test discipline and names:
  - Exactly **6** new top-level functions appended to `backend/tests/lifecycle_test.go`:
    1. `TestL04ReviewQueueFiltersAuthAndTenantScope`
    2. `TestL04DecideValidationReplayAndOrderErrors`
    3. `TestL04DecideAcceptPromotesAnswerAndRefreshesReceipt`
    4. `TestL04DecideRejectNonAnswerAndSlotConflict`
    5. `TestL04CentralQuarantineDispositionLatticeAndAnswerHashUnion`
    6. `TestL04EdgeToCentralEndToEndReviewAndLateArrival`
  - Whole `lifecycle_test.go` verified: **0** `t.Run(`, **0** `time.Sleep(`, **0** new imports, `+1639/-0` (`git diff --numstat HEAD`) so every pre-existing byte is untouched. Tests use bounded loops, fresh harnesses, existing imports/helpers, and literal SQL/string concatenation (no `fmt`/`strconv` added).
  - Coverage: queue auth/missing-token 403/role rules/institution scope/cross-tenant 200 empty list vs detail 403/filters + enum/limit/offset validation/clamping/ordering/`total` vs page; decision pre-tx 400s, cross-tenant 403 before closed/replay, closed-session 409 before replay, exact `decision_id` replay (`replayed:true`, stored timestamps/pointers, 0 writes) vs parameter-mismatch 409, already-decided 409, order precedence; ACCEPT promotion into `answer_ops` + `answer_operation`/`quarantine_record` outbox + single `mutation_seq` bump + audit `target=quarantine_id`, slot-occupied 409 rollback with zero partial writes, `AWAITING_REVIEW ↔ SUBMITTED` receipt revision bumping with immutable `submitted_at`/`submission_id`/`epoch` vs unchanged-tuple zero revision write, non-answer accept/reject never promoting into `answer_ops`/`events`, last-pending decision flipping status and non-last leaving status unchanged; central lattice all 7 cases (same-disposition no-op, PENDING→ACCEPTED/REJECTED update, stale PENDING after ACCEPTED/REJECTED accepted 0-write no-regression, ACCEPTED↔REJECTED `content_conflict`, identity mismatch conflict, new-row insert) plus `computeAnswerHashes` `UNION` (ops-only sitting included, receipt-only sitting included, `SyncAck.AnswerHashes` 64-hex hashes and `RecordSyncAck` edge `central_hashes`); full edge→central `SendOnce` end-to-end review and late-arrival flow (post-submit seq 3 `after_deadline` quarantine + `PARTIAL_CONFLICT` + receipt rev `AWAITING_REVIEW`, `consecutiveAck` gap `ack_seq=1`/`highest_committed_seq=3` after promotion, ACCEPT decision syncs promoted answer and receipt revision to central, stale undelivered `PENDING_REVIEW` quarantine outbox copy arriving after `ACCEPTED` does not regress central disposition).

- New TS suite behavior (`apps/candidate-web/test/journal-review.test.ts`, 7 tests covering spec items (a)–(g)):
  - (a) `after_deadline` conflict with unchanged `ack_seq` persists `review_pending_seqs` to `MemoryStorage` and survives fresh `DurableJournal` reconstruction (`CONFLICT_PENDING_REVIEW`, excluded from `pendingOperations()`/`buildAnswerBatch()`); acks validated against `answer-ack` schema.
  - (b) Repeated/overlapping `after_deadline` seqs deduplicate and sort (`[1,3]`) with zero redundant storage writes on identical re-ack.
  - (c) Non-`after_deadline` conflict reasons (`content_conflict`, `stale_epoch`, `stale_client`, `invalid_epoch`) are not persisted into `review_pending_seqs` (`[]`) while still setting `CONFLICT_PENDING_REVIEW`; `TRANSFER_REQUIRED` status stays `TRANSFER_REQUIRED` while still persisting `after_deadline` seq.
  - (d) `pendingOperations()`/`buildAnswerBatch()` exclude review seqs (`[1,3]`, then `[]`/`null` when all unacked seqs are review-pending) while `buildSubmitRequest().final_seq` stays max local seq (`3`); batch and submit request validated by Ajv.
  - (e) `markSubmitted` with `AWAITING_REVIEW` (`revision:2`) holds `CONFLICT_PENDING_REVIEW` and preserves review seqs (including argumentless `markSubmitted()` fallback and reload); `SUBMITTED` (`revision:3`) sets `SAVED` and clears `review_pending_seqs` across reload. Receipt fixtures validated via `loadValidator().validate('receipt', ...)` (exercising optional `revision`).
  - (f) `resume` with `AWAITING_REVIEW` receipt returns `[]` and holds `CONFLICT_PENDING_REVIEW` (both same device and fresh device learning `AWAITING_REVIEW` from server); `resume` with `SUBMITTED` receipt clears `review_pending_seqs` and settles to `SAVED`. `sitting-sync-state` fixtures validated via `loadValidator()`.
  - (g) Constructor restore from persisted unsorted/duplicated `review_pending_seqs` (`[2,1,2]`) normalizes to `[1,2]` and never falsely reaches empty-`pendingOperations()` `SAVED` (stays `CONFLICT_PENDING_REVIEW` through restore and `resume`).

- Privacy / outreach / ADR locks and non-claims:
  - ADRs `014`–`017` byte-unchanged; `docs/privacy/checklist.md` unchanged (all 10 item Status cells `OPEN` and line 3 `OPEN`, 10/10 `OPEN`); `docs/outreach/mnara-survey.md` unchanged (§27 12/12 `**OPEN**`); `docs/outreach/mnara-survey-email.txt` byte-unchanged and unsent by agent. Mnara unknowns and privacy items remain **OPEN**. All evidence above is synthetic/local software-level proof only; real SEB kiosk lockdown **EXTERNAL**, Q1 physical power-loss **EXTERNAL**, Q2 camera-disconnect **Unproven / EXTERNAL**, L-07 physical power/firmware/UPS validation **EXTERNAL**.
  - **Commit state (at Slice 3 gate time): Slice 3 was UNCOMMITTED and UNPUSHED.** No `git add`, `git commit`, or `git push` was performed for Slice 3 during that slice. Post-slice reconciliation (recorded during Slice 4): the user explicitly approved committing Slice 3 as `67f5eca1e5c718612797e88fca10c1b96a11c96b` (`67f5eca`, parent `6f3931c`) and pushing it to `origin/main`. At Slice 4 start, local `main` and `origin/main` both equal `67f5eca` (`0` ahead / `0` behind); Slice 4 work sits **uncommitted** on top of `67f5eca`.

### Slice 4 - COMPLETE (**uncommitted and unpushed**, paused for `next`)

- Scope delivered (L-03 health/sync projection + remaining L-05 close/purge/scope coverage in `backend/tests/health_test.go` only; **no** production code edits, no Slice 5 retention, no Slice 6 backup, no Wave 3, no Wave 4 retry/backoff/UI/WebSockets/SSE, no new transport behavior):
  - **Test-only Slice 4 coverage (`backend/tests/health_test.go`, untracked, gofmt-clean):** 14 top-level functions, all `TestL03...`/`TestL05...` with zero `t.Run`, zero `t.Sleep`, and zero `t.Parallel`.
    1. `TestL03DeriveConnectionAndThresholdRules`
    2. `TestL03TouchAndMutationSemantics`
    3. `TestL03EventTouchOfflineSignalAndQuarantineRules`
    4. `TestL03RecordSyncAckConflictsWatermarksAndReceiptRevisions`
    5. `TestL03HealthAndStatusAuthScopeAndExactJSON`
    6. `TestL03HealthzExactJSONGlobalPendingAndAgeRules`
    7. `TestL03CandidateSyncExactJSONAndCredentialNoTouch`
    8. `TestL03SharedOutboxScopeAcrossSittingsAndSessions`
    9. `TestL03SyncPrecedenceAndWatermarkCutoffRules`
    10. `TestL03StatusDeadlineRulesAndScopeOrdering`
    11. `TestL03LifecycleGrantExpiryReviewSubmitAndReadNoTouch`
    12. `TestL05OperatorCloseGatesExemptionsReplayAndExactJSON`
    13. `TestL05PurgeGateOrderScopeAndFailedGateNoTouch`
    14. `TestL05PurgeDeletesRetainsAuditPostPurgeScopeAndCentralInspect`
  - Helper discipline: new helpers are only lowercase `l03...`/`l05...` (`l03SetNow`, `l03AuthForSitting`, `l03Health`, `l03Status`, `l03InsertOutbox`, `l03InsertConflict`, `l03InsertSittingRow`, `l03InsertClosure`, `l03InsertHealth`, `l03MustRFC3339`, `l03HealthColsSnapshot`, `l03SeedFiveHealthCols`, `l05ProvisionAndSubmit`, `l05CloseHTTP`, `l05PurgeHTTP`, `l05StatusHTTP`, `l05InspectCentral`, `l05StatusEntryMap`, `l05ExactKeys`, `l05AssertFiveNoTouch`). No existing helper modified.
  - L-03 coverage: `DeriveConnection` threshold/parse boundaries (nil/missing last-seen=OFFLINE,nil; bad now/last-seen fail closed; exact stale/offline boundaries; future clamp to 0/ONLINE; half-second case asserts implementation behavior — age `10.5s` is STALE while returned `seconds_since_last_seen` truncates to 10), `SetHealthThresholds` validation (zero/non-positive/NaN/Inf/out-of-order), `touchConnectionTx` no-row no-op, authenticate/provision touch+bump, `TouchSittingCredential` success touch+bump + missing-row no-op, answer/event touch semantics (no heartbeat refresh on `TOUCHED` event), `OFFLINE_SIGNAL` offline precedence, quarantine touch+bump, `RecordSyncAck` rollback/no-op/conflict-watermark/accepted-receipt-revision advancement/clean-ack watermark clear/idempotent replay/committed_at gating, health auth scope and exact 14-key JSON, status auth scope and exact 4+9-key JSON including `SCHEDULED` count and 200 `[]` for no-sitting session, `/healthz` exact 4-key JSON + global pending + future-age clamp, candidate sync exact 8-key JSON + credential no-touch, shared outbox scope across sittings/sessions, sync precedence (`CONFLICT` over `PENDING`), clean-ack watermark cutoff behavior, malformed deadline 500 generic, lifecycle grant/expiry/review/submit/read no-touch rules.
  - L-05 coverage: operator close gates/exemptions/replay/exact 6-key `CloseReport` JSON (including `Cache-Control: no-store`), close conflict 409 returns populated 6-key `CloseReport` directly (not domain error envelope), purge gate order (reason/role/scope/closed/pending/outbox/hash mismatch/unsubmitted-exemptions), failed-gate no-touch/no-delete, successful purge deletes target rows and retains `staff_audit`/`sitting_transitions`/`time_grants`/`review_decisions`/`retention_runs`/`session_closures`/`session_assessment_class`/`submission_revisions`, post-purge scope (original operator with prior `operator_close` audit can read 200 empty sittings; fresh same-institution operator without prior audit gets 403; repeat purge by same authorized actor succeeds and adds another `purge_closed_session` audit; purge-after-purge by fresh operator denied), central inspect remains available and returns exact 4 numeric count keys after edge purge.

- Changed files for Slice 4 (working tree vs `HEAD` = `67f5eca`, all **uncommitted and unpushed**):
  - New test file: `backend/tests/health_test.go` (untracked).
  - Existing modified production files left in place and not modified by Slice 4 test work: `backend/internal/domain/service.go` (`+352/-28` in working tree), `backend/internal/edge/server.go` (`+28/-0`), `backend/internal/domain/health.go` (new, untracked).
  - Doc: `docs/delivery-board.md` (this update only).
  - Untouched by Slice 4 edits: all pre-existing Go test files (`security_test.go`, `durability_test.go`, `harness_test.go`, `regression_test.go`, `lifecycle_test.go`), all 5 pre-existing TS test files, contracts/schemas/fixtures, `apps/candidate-web/src/journal.ts`, ADRs `014`–`017`, `docs/privacy/checklist.md`, `docs/outreach/mnara-survey-email.txt`, and `docs/outreach/mnara-survey.md`.

- Exact gates run on final Slice 4 working tree (each run separately with explicit workdir, never chained with `&&`, all exit 0):
  - Workdir `C:\HOME\apex\backend`:
    - `gofmt -w tests/health_test.go` → exit 0, **no output**.
    - `gofmt -l internal tests cmd` → exit 0, **no output**.
    - `go build ./...` → exit 0, **no output**.
    - `go vet ./...` → exit 0, **no output**.
    - `go test ./...` → exit 0, exact output:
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
      ok  	apex/backend/tests	91.750s
      ```

- Hash / protected-snapshot / classification results (27-file pre-Wave-2 snapshot `C:\Users\elija\AppData\Local\Temp\opencode\verify_wave2.py`, `sha256` map, **27** keys):
  - `Total keys in sha256 map: 27`
  - `Unchanged vs snapshot (24)`
  - `Changed vs snapshot (3)`
  - `Missing vs snapshot (0)`
  - Unchanged (24): `apps/candidate-web/test/contracts.test.ts`, `apps/candidate-web/test/journal.test.ts`, `apps/candidate-web/test/regression.test.ts`, `apps/candidate-web/test/seb-probe.test.ts`, `apps/candidate-web/test/seb-survival.test.ts`, `backend/tests/durability_test.go`, `backend/tests/harness_test.go`, `backend/tests/regression_test.go`, `contracts/schemas/v1/answer-ack.schema.json`, `contracts/schemas/v1/answer-batch.schema.json`, `contracts/schemas/v1/answer-operation.schema.json`, `contracts/schemas/v1/event-ack.schema.json`, `contracts/schemas/v1/event-batch.schema.json`, `contracts/schemas/v1/event-envelope.schema.json`, `contracts/schemas/v1/quarantine-record.schema.json`, `contracts/schemas/v1/receipt.schema.json`, `contracts/schemas/v1/sitting-sync-state.schema.json`, `contracts/schemas/v1/submit-request.schema.json`, `contracts/schemas/v1/sync-ack.schema.json`, `contracts/schemas/v1/sync-batch.schema.json`, `contracts/schemas/v1/transfer-request.schema.json`, `contracts/schemas/v1/transfer-response.schema.json`, `docs/outreach/mnara-survey-email.txt`, `docs/privacy/checklist.md`.
  - Changed (3, approved Slice 2 files only): `backend/tests/security_test.go`, `contracts/fixtures/v1/contract-cases.json`, `contracts/schemas/v1/definitions.schema.json`.
  - Missing (0): none.
  - Verifier also printed LF→CRLF warnings for `backend/internal/domain/service.go` and `backend/internal/edge/server.go`; warnings only, no file content changes.

- Key Slice 4 behavior decisions captured by tests (implementation-aligned):
  - `DeriveConnection` compares raw durations before integer truncation: a 10.5s age is classified `STALE` (`> staleAfter`) while `seconds_since_last_seen` is truncated to `10`.
  - `GrantTimeByStaff` uses `Service.Now()` as the base when no future deadline exists; deterministic grant assertions set `Service.Now` via `l03SetNow` before calling.
  - `IngestAnswers` touches connection and bumps mutation; submit bumps mutation but does not touch the five connection columns; `FinalizeByStaff` after `SUBMITTED` is idempotent receipt return (not conflict) and does not touch/bump.
  - Malformed deadline in a session status projection fails closed as HTTP 500 generic error (`{"error":"internal error"}`); malformed-deadline coverage uses an isolated session.
  - Clean `RecordSyncAck` watermark advancement for a sitting requires the sitting’s answer hash to be present in `AnswerHashes`; a clean ack with an empty hash map does not advance that sitting’s clean watermark.
  - `l03SeedFiveHealthCols` UPSERTs `sitting_health` because provision/authenticate may already create the row.
  - Closure-only empty-session status for the default institution operator requires a prior `operator_close` audit for that session.
  - Central `/api/v1/inspect/sittings/{id}` returns numeric count fields (`answer_ops`, `events`, `quarantine`, `submissions`), not arrays.
  - Purge-success central-inspect proof drains edge outbox with the real harness clock so central receives the submission; close-gate tests avoid `drainOutbox` and instead mark outbox delivered + insert matching `central_hashes` deterministically.
  - Close conflict is special-cased: HTTP 409 returns the populated 6-key `CloseReport` body directly; purge/conflict errors use the normal domain error envelope.
  - Repeat purge by the same authorized actor succeeds and inserts another `purge_closed_session` audit row.
  - Post-purge status: original operator with prior `operator_close` audit gets 200 with empty `sittings`; fresh same-institution operator without prior audit gets 403; purge-after-purge by that fresh operator also gets 403.

- Non-claims / locks unchanged:
  - Privacy checklist remains 10/10 `OPEN` (line 3 and all 10 Status cells `OPEN`); Mnara §27 remains 12/12 `OPEN`; `docs/outreach/mnara-survey-email.txt` unchanged and unsent by agent.
  - ADRs `014`–`017` unchanged. Real SEB kiosk lockdown **EXTERNAL**. Q1 physical power-loss **EXTERNAL**. Q2 camera-disconnect **Unproven / EXTERNAL**. L-07 physical power/firmware/UPS validation **EXTERNAL**.
  - All evidence above is synthetic/local software-level proof only.

- **Commit state: Slice 4 is UNCOMMITTED and UNPUSHED.** No `git add`, `git commit`, or `git push` was performed for Slice 4. `HEAD` of both `main` and `origin/main` remains `67f5eca1e5c718612797e88fca10c1b96a11c96b`.

## Pause rule

After each slice's gates and hash checks pass, update this board with exact commands, results, changed files, and recomputed percentage, report to the user, and **stop** until the user says `next`.
