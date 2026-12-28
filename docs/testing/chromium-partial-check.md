# Partial browser storage check on this dev machine (NOT SEB, NOT a power cut)

Date: 2026-12-28. Environment: Windows 11 Pro dev machine, Google Chrome driven by `agent-browser` with a persistent `--profile` under `$env:TEMP\apex-laptop-check\browser-profile`, against the local Go edge on `http://127.0.0.1:8443/seb-check?session=1` (development mode, no `-seb-config-key`, plain HTTP; `/seb-check` and `/seb-probe.js` served by the edge).

**What this proves:** real Chromium accepts `db.transaction(store, 'readwrite', { durability: 'strict' })` (reported `durability: 'strict'`), and both `localStorage` and IndexedDB survive a clean browser close and a forced kill of all 11 Chrome processes at short write→kill delays.

**What this does NOT prove:** it is **not** official Safe Exam Browser / CEF, **not** under SEB kiosk mode, **not** using SEB's `%LOCALAPPDATA%\SafeExamBrowser\` profile, and **not** a hardware power cut. Windows kept its OS page cache throughout; disk-flush behavior under a hard power-off (Q1) is still **UNPROVEN**. The Q1 results tables in `docs/testing/seb-early-check.md` §7 remain unfilled until a real SEB laptop check is run.

## Bug found and fixed by this run

`openProbeDB` in `apps/candidate-web/seb-probe.js` originally called `db.createObjectStore()` inside `request.onsuccess`. Real Chromium throws `InvalidStateError` there (schema changes require a `versionchange` transaction), so the write promise hung and the check page never displayed its report. The in-memory IndexedDB double had masked this. Fixed by creating the store in `request.onupgradeneeded`; `seb-probe.d.ts` and `test/seb-probe.test.ts` now model `onupgradeneeded` and reject `createObjectStore` outside an upgrade.

A second issue appeared when automating the check page: clicking **Write known entries** or **Inspect what survived** before the ES module attached its listeners produced no action or `No check run yet.` (trials 7 and 9). `seb-check.html` now starts with those buttons disabled and enables them only after all listeners are attached, showing `Probe ready`; it also uses `PROBE_DB_VERSION` in the reset handler. Verified in Chromium: `Probe ready`, buttons enabled, fresh `written_at` timestamps on both backends, `durability: 'strict'`, `SURVIVED` on inspection.

## Interruption results

Expected snapshot for both backends: `client_token = 44444444-4444-4444-8444-444444444444`, `epoch = 1`, `ack_seq = 1`, `operations = [1:aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaa1=SEB-SURVIVAL-Q1, 2:aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaa2=SEB-SURVIVAL-Q2]`, `next_seq = 3`, `pending_seqs = [2]`.

| Interruption | Trial | Delay after write (s) | `localStorage` | `indexedDB-strict` | Notes |
|---|---|---|---|---|---|
| Clean browser close/reopen | 1 | ~9.6 | SURVIVED (exact) | SURVIVED (exact, `durability=strict`) | Fresh `written_at` on both |
| Force-kill all 11 Chrome processes | 2 | 0.8 | SURVIVED (exact) | SURVIVED (exact, `durability=strict`) | Fresh `written_at` on both |
| Force-kill all 11 Chrome processes | 3 | 0.32 | SURVIVED (exact fields) | SURVIVED (exact) | `localStorage.written_at` stale from previous write |
| Force-kill all 11 Chrome processes | 4 | 0.32 | SURVIVED (exact fields) | SURVIVED (exact) | `localStorage.written_at` stale from previous write |
| Force-kill all 11 Chrome processes | 5 | 0.31 | SURVIVED (exact fields) | SURVIVED (exact) | `localStorage.written_at` stale from previous write |
| Force-kill all 11 Chrome processes | 6 | 0.31 | SURVIVED (exact) | SURVIVED (exact, `durability=strict`) | Fresh `written_at` on both |
| Force-kill all 11 Chrome processes | 8 | 0.25 | SURVIVED (exact fields) | SURVIVED (exact) | `localStorage.written_at` stale from previous write |
| Force-kill all 11 Chrome processes | 10 | 0.25 | SURVIVED (exact) | SURVIVED (exact, `durability=strict`) | Fresh `written_at` on both; full JSON example below |

Trials 7 and 9 were discarded: the Inspect click raced the ES-module load and returned `No check run yet.`

### Full raw report — trial 10 (0.25 s delay, force-kill 11 Chrome processes)

```json
{
  "origin": "http://127.0.0.1:8443",
  "localStorage": {
    "backend": "localStorage",
    "storage_key": "apex.journal.v1.00000000-0000-4000-8000-000000000001",
    "status": "SURVIVED",
    "client_token": "44444444-4444-4444-8444-444444444444",
    "epoch": 1,
    "ack_seq": 1,
    "operations": [
      "1:aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaa1=SEB-SURVIVAL-Q1",
      "2:aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaa2=SEB-SURVIVAL-Q2"
    ],
    "next_seq": 3,
    "pending_seqs": [2],
    "written_at": "2026-12-28T07:32:36.495Z",
    "inspected_at": "2026-12-28T07:32:39.454Z",
    "approx_write_to_inspection_ms": 2959,
    "recorded_delay_ms": 250,
    "durability": null
  },
  "indexedDB_strict": {
    "backend": "indexedDB-strict",
    "storage_key": "apex.journal.v1.00000000-0000-4000-8000-000000000001",
    "status": "SURVIVED",
    "client_token": "44444444-4444-4444-8444-444444444444",
    "epoch": 1,
    "ack_seq": 1,
    "operations": [
      "1:aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaa1=SEB-SURVIVAL-Q1",
      "2:aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaa2=SEB-SURVIVAL-Q2"
    ],
    "next_seq": 3,
    "pending_seqs": [2],
    "written_at": "2026-12-28T07:32:36.542Z",
    "inspected_at": "2026-12-28T07:32:39.454Z",
    "approx_write_to_inspection_ms": 2912,
    "recorded_delay_ms": 250,
    "durability": "strict"
  }
}
```

Raw per-trial captures from the run are in `$env:TEMP\apex-laptop-check\kill-trial-*.txt` (outside the repository).

## Next required step (not executable here)

Run `docs/testing/seb-early-check.md` §7 on the Windows laptop with official SEB, trusted CA and kiosk mode, including **at least 6 consecutive hard power-offs at the shortest delay** plus 3 at ~2 s and 3 at ~5 s, recording exact survival and delay for both backends per trial. This dev machine has no SEB installed and cutting its power would terminate the agent session, so physical Q1 evidence must come from the separate laptop.
