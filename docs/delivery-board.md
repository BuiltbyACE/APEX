# APEX Delivery Board — Wave 2 (L-01–L-07)

Scope: **synthetic/local only**, branch `main`, local commits only (no push). Waves 3 (`A-*`) and 4 (`R-*`) are not authorized. Pause after every slice until the user says `next`.

## Baseline checkpoint and last green gates

- Wave 1 local checkpoint commit: `43b8e25f35a9ea82bfa55c4e33b5a91acdab53ad` (parent `dad52834bea6ad8e641aea99f64abf5b7b4dc582`, branch `main`, not pushed). The pre-code spec's reference to `HEAD == dad5283` predates the user's explicit approval of this Wave 1 checkpoint commit; `HEAD` now remains pinned at `43b8e25` with no further commits.
- Last green gates (Wave 1, run immediately before commit `43b8e25`):
  - `go test ./...` from `backend/`: PASS (`apex/backend/internal/contracts` ok, `apex/backend/tests` ok 53.217s).
  - `npm test` from `apps/candidate-web`: PASS (5 test files, 28 tests passed).
  - `npm run typecheck` from `apps/candidate-web`: PASS (clean `tsc`).

## Progress summary

- Wave 2 slice completion: **1/6 slices complete (16.7%)**. Slice 1 gates green; paused for `next`.
- External gates unchanged and non-blocking for synthetic work: privacy checklist **10/10 OPEN**, Mnara §27 **12/12 OPEN**, real SEB kiosk lockdown **EXTERNAL**, Q1 hardware power-cut durability **EXTERNAL**, Q2 camera-disconnect detection **Unproven / EXTERNAL**, L-07 physical power/firmware/UPS validation **EXTERNAL**. `OFFLINE` in health projections means device-credential contact freshness only (landed in Slice 4).

## Six-slice plan and status

| Slice | Scope (L-items) | Main deliverables | Proof gates | Status |
| --- | --- | --- | --- | --- |
| 1 | Sitting state machine, staff lifecycle routes, time grants, shared tx helpers, candidate write gates (part of L-01, L-05, L-03 schema/bump base) | 11 edge DDL tables + shared `submission_revisions` on edge+central (edge 11→22 user tables, central 10→11), `PRAGMA foreign_keys=1` assert; `outboxTx` + `outbox_index` and `quarantineTx` insert-gated outbox; `bumpMutationTx`; `transitionSittingTx`, `provisionSittingTx`; `Pause`/`Resume`/`Terminate`/`Cancel`/`Activate`/`Expire` + `GrantTimeByStaff`; 7 HTTP routes (`/pause`, `/resume`, `/terminate`, `/cancel`, `/activate`, `/expire`, `/time-grant`); `IngestAnswers`/`Submit`/`Transfer` state & deadline gates; strict `decodeStrict`/`readReasonBody`; `backend/tests/lifecycle_test.go`. Staff `/finalize` HTTP route and receipt revisions land in Slice 2. | `gofmt`, `go build ./...`, `go vet ./...`, `go test ./...` from `backend/`; 27-file SHA-256 snapshot unchanged | IN PROGRESS |
| 2 | Versioned receipts, staff finalize, deadline worker, `security_test.go:469` approved edit (L-02) | `Receipt.Revision` + schema `revision` + TS `revision?: number` + 2 appended contract cases (38→40); `commitSubmission` refactor + `submission_revisions`; `FinalizeByStaff` + `POST /api/v1/edge/sittings/{id}/finalize`; `ProcessDueDeadlines` + `-deadline-interval` default 1s + `edge/deadline.go`; only `security_test.go:469` `"TIME_EXPIRED"`→`"SUBMITTED"` edit | Go build/vet/test green; `npm test` + `npm run typecheck`; 40 contract cases with first 38 unchanged; snapshot diff showing only approved line 469 | PENDING |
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

Protected-file integrity check: compare SHA-256 of every file in `C:\Users\elija\AppData\Local\Temp\opencode\wave2_pre_snapshot\sha256.json` (`sha256` map, 27 files) against its recorded pre-Wave-2 hash, allowing only `backend/tests/security_test.go` after Slice 2's single approved line-469 change.

## Standing invariants (all slices)

- No `git checkout --`, `git restore`, `git clean`, worktrees, push, or commits beyond `43b8e25`.
- Existing Go tests byte-identical except the single approved `security_test.go:469` edit in Slice 2. Existing TS tests byte-identical.
- New Go tests only in `lifecycle_test.go`, `health_test.go`, `retention_test.go`, `backup_test.go` under top-level `TestL01...`–`TestL07...` with zero `t.Run` and zero `time.Sleep`. New TS tests only in `apps/candidate-web/test/journal-review.test.ts`.
- No edits to ADRs `014`–`017` or `docs/outreach/mnara-survey-email.txt` (SHA-256 `4a0867bc45949c343d6ed780ccb14e243973676c0c30cbad7a8f497b04d76f87`).
- Privacy checklist: all 10 Status cells `OPEN` and line 3 `OPEN` (only item 6 description cell may note the synthetic mechanism in Slice 5). Mnara §27: all 12 unknowns `OPEN`.
- Never claim real SEB, Q1, camera-disconnect (Q2), or physical power-loss proof from synthetic tests.

## Changed-files log and slice verification results

### Slice 1 - COMPLETE (paused for `next`)

- Production files: `backend/internal/store/sqlite.go`, `backend/internal/domain/service.go`, `backend/internal/domain/lifecycle.go` (new), `backend/internal/domain/finalization.go` (new, `GrantTimeByStaff` only), `backend/internal/edge/server.go`.
- New test file: `backend/tests/lifecycle_test.go` (`TestL01*`, `TestL05*`; no `t.Run`, no `time.Sleep`).
- Doc file: `docs/delivery-board.md`.
- Gates (`backend/`): `gofmt -l internal tests cmd` clean; `go build ./...` pass; `go vet ./...` pass; `go test ./...` pass (`ok apex/backend/tests 41.586s`, other packages ok/cached/no test files).
- Hash/protection check: 27-file pre-Wave-2 snapshot `HASH_OK (27/27 unchanged)` (`C:\Users\elija\AppData\Local\Temp\opencode\wave2_pre_snapshot\sha256.json`, `sha256` map). `backend/tests/security_test.go` unchanged (Slice 2 line 469 edit not made).
- Compatibility note (explicit, no locked test edited): spec text asked to reject transfer for all terminal states, but locked Wave 1 `TestS02SittingStateRequiresBoundCredential` transfers a `SUBMITTED` sitting for credential rotation. Slice 1 blocks transfer only for hard-terminal `TERMINATED|CANCELLED` and allows `SUBMITTED|TIME_EXPIRED` so existing tests remain byte-identical. Needs reconciliation decision in Slice 2/spec follow-up.

## Pause rule

After each slice's gates and hash checks pass, update this board with exact commands, results, changed files, and recomputed percentage, report to the user, and **stop** until the user says `next`.
