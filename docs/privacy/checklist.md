# Privacy and children's data gate

Status: **OPEN — blocks any real student data and the Pilot 1 dry run** (architecture §19, §24.2).

This milestone uses synthetic identifiers and synthetic answer values only. No names, rosters, student images, camera frames or real examination content are stored, transmitted or processed. Camera development uses consenting adults and saves no frames by default (`apps/candidate-web/src/seb-check.ts` stops the stream immediately).

## Required before any student data or dry run with student volunteers

| # | Item | Owner | Status |
|---|---|---|---|
| 1 | Jurisdiction determination and applicable law (Kenya / Kenya Data Protection Act 2019 confirmed; ODPC guidance on children's data and applicability still to be assessed) | Legal / Mnara contact | OPEN — confirmed country and Act; legal assessment pending |
| 2 | DPIA / children's data impact assessment, including camera monitoring and automated analysis risks | Legal + technical lead | OPEN — start now |
| 3 | Controller / processor roles for school, Mnara and this project, documented in a data processing agreement | Legal / school | OPEN |
| 4 | Parent/guardian consent process and age-appropriate child notice (plain language, what is observed, who sees it) | School + legal | OPEN — start now |
| 5 | No-camera option and equivalent exam access for families who decline | School | OPEN (exception path designed in §13.2, process not yet confirmed) |
| 6 | Retention schedule for operations, events, receipts, quarantine, exports and camera signals; deletion procedure | Legal + operations | OPEN |
| 7 | Access control and role matrix (who can read answers, events, quarantine, exports) | Technical lead + school | OPEN (partial Wave 1 enforcement: per-sitting `X-Device-Credential` and named invigilator/operator checks exist; full role matrix for answers/events/quarantine/exports, central tenant scoping and institutional sign-off are not in place) |
| 8 | Student data access, correction and deletion request process with named contact | School / DPO | OPEN |
| 9 | Incident contact, escalation path and breach notification procedure | School / DPO | OPEN |
| 10 | Confirm no images or recording in Pilot 1 (ADR 007) and that monitoring never makes misconduct decisions (ADR 009) | Technical lead + invigilators | OPEN for pilot sign-off |

## Parallel work now

Items 1, 2 and 4 are legal/process tasks that run in parallel with the durability build. Any design change they require (for example different consent capture, retention deletion tooling, or excluding an event category) is part of the build before pilot features start.

Starting drafts (not sent, not legally approved): `docs/privacy/consent-process.md` (plain-language baseline, parent/guardian notice and child assent, process steps), `docs/privacy/review-pack.md` (reviewer questions and blank sign-off fields), and `docs/outreach/mnara-survey.md` / `docs/outreach/mnara-survey-email.txt` (§27 infrastructure and consent questions for Mnara). Sending or issuing any of them requires the Mnara/school contact channel and legal review.

**Hard stop:** do not load names, rosters, student images or real exam content, and do not run the dry run with student volunteers, until every row above is closed and signed off.
