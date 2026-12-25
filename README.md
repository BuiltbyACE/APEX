# Apex

Examination and integrity platform foundation per `docs/architecture/Examination-Platform-Architecture (1).md` v0.2 (§23 current scope).

**Stopped at the §23 boundary.** No pilot features (authoring, sittings, dashboard, results, framing contracts, Python camera prototype) are implemented yet. Synthetic data only; no real student data.

## Layout

- `contracts/schemas/v1/` — JSON Schema draft 2020-12 wire contracts (single source of truth).
- `contracts/fixtures/v1/` — shared valid/invalid message cases and canonical answer hash vectors.
- `contracts/README.md` — canonical answer hash v1 and dedup keys.
- `backend/` — Go edge service, stub central receiver, SQLite durability core and automated failure harness.
- `apps/candidate-web/` — TypeScript shared validation, canonical hash, durable journal and client token, SEB early-check page (`seb-check.html`) and browser survival probe (`seb-probe.js`).
- `docs/architecture/Examination-Platform-Architecture (1).md` (v0.2 architecture), `docs/architecture/foundation.md`, `docs/decisions/`, `docs/privacy/checklist.md`, `docs/testing/`.

## Run tests

```powershell
# Go contracts + durability harness (G1, G2, G3, G4, G5, G7, G8, G9, G10 + extras)
cd backend; go test ./... -count=1

# TypeScript shared fixtures + journal/SEB checks
cd apps/candidate-web; npm install; npm test; npm run typecheck
```

## Run the edge and stub central locally (synthetic only)

```powershell
# Terminal 1 — stub central
cd backend
go run ./cmd/central -auth-token test-central-token -db data/central.sqlite

# Terminal 2 — edge
go run ./cmd/edge -staff-token test-staff-token `
  -central-url http://127.0.0.1:8081 -central-token test-central-token `
  -seb-config-key <config-key-digest> -db data/edge.sqlite
```

Use `-tls-cert` / `-tls-key` for HTTPS in real SEB, with `-seb-config-key` set to the 64-character Config Key from SEB Config Tool. Edge checks the real SEB header `X-SafeExamBrowser-ConfigKeyHash = SHA256(requestURL + Config Key)`, or the SEB JS API value `X-Apex-SEB-Config-Key` verified against the declared `X-Apex-SEB-Page-URL` (same-origin). Private keys and `.seb` configs must stay outside this repository. Full Windows laptop certificate + SEB setup, kiosk-mode kill/hard power-off instructions, and the localStorage vs IndexedDB strict survival check are in `docs/testing/seb-early-check.md`; automated reports run with `npm test` in `apps/candidate-web` (`test/seb-survival.test.ts`, `test/seb-probe.test.ts`).

`npm audit` reports 3 dev-only vulnerabilities (`vitest`, `@vitest/mocker`, `tinypool`; 2 critical, 1 moderate). None ship to the candidate page. No upgrades were applied; proposed fix is `vitest@5.1.2` (semver-major devDependency) when approved. See `docs/testing/npm-audit.md`.

## Not yet done / blocking

- Real SEB HTTPS early check on a Windows laptop (journal and client token survival after close SEB / kill process / cut power, Config Key verification, camera permission): **pending execution on a machine with official SEB and trusted CA**; step-by-step instructions and results table are in `docs/testing/seb-early-check.md`. The automated survival probe writes known entries/token and reports exact survival for simulated close/kill/power-cut (`apps/candidate-web/test/seb-survival.test.ts`), but it cannot replace the real SEB/hardware run.
- Mnara survey answers (§27): enrolment, lab computers/webcams, OS, network, backup power, spare edge machine, install permissions, invigilators, question types, staging interface, jurisdiction/consent, home devices.
- Privacy/legal checklist (`docs/privacy/checklist.md`): DPIA, jurisdiction check, guardian consent, no-camera option, controller/processor roles, retention, access/deletion and incident contact. **Blocks all student data and the dry run.**
- Hardware pull-the-plug durability verification (Q1) on lab machines; automated harness covers the protocol but not disk flush behavior under real power loss.
