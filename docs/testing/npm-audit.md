# npm audit report (dev tooling only)

Captured with `npm audit --json` in `apps/candidate-web` on 2026-12-25. **No packages were upgraded.** Totals: 3 vulnerabilities (2 critical, 1 moderate), 7 prod (including the root package), 104 dev, 53 optional.

| Package | Severity | Direct / transitive | Advisories | Affected range |
|---|---|---|---|---|
| `vitest` (currently `^3.2.4`, resolved 3.2.7) | **critical** | Direct `devDependency` | GHSA-82fw-gwwq-j7x9 (moderate, path traversal / arbitrary file read via `@vitest/mocker` redirect mock), plus inherits `@vitest/mocker` and `tinypool` | `0.0.95 - 4.1.10` |
| `@vitest/mocker` | **moderate** | Transitive of `vitest` | GHSA-82fw-gwwq-j7x9 (CWE-22, CVSS 5.9, range `>=2.1.0 <4.1.11`); GHSA-qxg6-89mg-rqv8 (moderate, code injection via unauthenticated manual mock registration, CWE-94/116/306, CVSS 4.7, range `>=2.1.0-beta.7 <4.1.12`) | `<=4.1.11` |
| `tinypool` | **critical** | Transitive of `vitest` | GHSA-5gmw-xhrv-c9v3 (CWE-1321, prototype pollution gadget in worker options → RCE, `<=2.1.0`); GHSA-85c8-ppgw-ccpr (CWE-94/1321, prototype pollution gadget to RCE in `run()` options, `<2.1.2`) | `<=2.1.1` |

## Do any ship to the candidate page?

**No.** `vitest`, `@vitest/mocker` and `tinypool` are all in the `dev` dependency tree (`npm ls --omit=dev --all` shows only `ajv`, `ajv-formats`, `fast-deep-equal`, `fast-uri`, `json-schema-traverse`, `require-from-string`, plus the root package). None of them are imported by `seb-check.html` or `seb-probe.js`:

- `seb-check.html` is served verbatim by the Go edge with `Cache-Control: no-store` and imports only `/seb-probe.js` (zero npm imports).
- `seb-probe.js` is a dependency-free browser ES module.
- `src/*.ts` files are Node/TypeScript sources used by Vitest and `tsc --noEmit`; there is no bundler or `dist/` shipped to the browser. `src/contracts.ts` loads `ajv` / `ajv-formats` from `node_modules` for contract tests, not for the check page.

The advisories concern Vitest's dev server / worker and mocking APIs; they do not create a candidate-facing vulnerability in the check page as deployed here. They matter for the **developer/CI machine** running `npm test`.

## Proposed fix (not applied)

`npm audit` reports a single fix for all three: upgrade the devDependency `vitest` from `^3.2.4` to **`5.1.2`** (`isSemVerMajor: true`). That is a major-version jump (3 → 5) that may require test API or config changes, so it was **not applied automatically**. Recommendation:

1. Before the next verification run, approve upgrading `vitest` to `5.1.2` in `apps/candidate-web/package.json` and regenerating `package-lock.json` with `npm install`.
2. Re-run `npm test`, `npm run typecheck`, and `npm audit` to confirm 0 vulnerabilities and no behavioral regressions.
3. If the major upgrade breaks tests, pin a non-vulnerable release line only if `npm audit` confirms no advisories; otherwise keep the dev-only exposure documented and restrict `npm test` to trusted local/CI environments.

Alternative if no upgrade is wanted right now: keep as-is (dev-only, candidate page unaffected) and document the accepted risk above.
