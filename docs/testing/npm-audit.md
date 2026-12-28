# npm audit report (resolved)

Original capture with `npm audit --json` in `apps/candidate-web` on 2026-12-25: 3 vulnerabilities (2 critical, 1 moderate), all in the **dev** dependency tree (`npm audit --omit=dev`: 0 vulnerabilities). 7 prod (including the root package), 104 dev, 53 optional.

| Package | Severity | Direct / transitive | Advisories | Affected range |
|---|---|---|---|---|
| `vitest` (was `^3.2.4`, resolved 3.2.7) | **critical** | Direct `devDependency` | GHSA-82fw-gwwq-j7x9 (moderate, path traversal / arbitrary file read via `@vitest/mocker` redirect mock), plus inherited `@vitest/mocker` and `tinypool` | `0.0.95 - 4.1.10` |
| `@vitest/mocker` | **moderate** | Transitive of `vitest` | GHSA-82fw-gwwq-j7x9 (CWE-22, CVSS 5.9, `>=2.1.0 <4.1.11`); GHSA-qxg6-89mg-rqv8 (CWE-94/116/306, CVSS 4.7, `>=2.1.0-beta.7 <4.1.12`) | `<=4.1.11` |
| `tinypool` | **critical** | Transitive of `vitest` | GHSA-5gmw-xhrv-c9v3 (CWE-1321, prototype pollution gadget → RCE, `<=2.1.0`); GHSA-85c8-ppgw-ccpr (CWE-94/1321, `run()` options prototype pollution → RCE, `<2.1.2`) | `<=2.1.1` |

## Candidate page exposure

**None.** `seb-check.html` and `seb-probe.js` have zero npm imports; there is no bundler or `dist/`. `npm ls --omit=dev --all` shows only `ajv`, `ajv-formats`, `fast-deep-equal`, `fast-uri`, `json-schema-traverse`, `require-from-string`, plus the root package. The advisories concerned Vitest's dev server / worker and mocking APIs on the developer/CI machine running `npm test`.

## Fix applied (2026-12-28)

Upgraded `devDependency` `vitest` from `^3.2.4` to `^5.1.2` and regenerated `apps/candidate-web/package-lock.json`. No test, config or source changes were needed.

Verification after upgrade:

- `npm test` — 4 test files, 23 tests passed (Vitest 5.1.2).
- `npm run typecheck` — passed (`tsc --noEmit`).
- `npm audit` — **0 vulnerabilities**.
