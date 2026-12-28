# ADR 013 — Mnara pilot boundary and §27 survey status

Status: **CONFIRMED DECISIONS + OPEN ITEMS** (2026-12-28). Source: Mnara §27 survey resolution provided by the project owner. This record separates established decisions from items that are still unknown; it does **not** promote proposals or assumptions into approved architecture decisions.

## Confirmed decisions (not assumptions)

| Decision | Value |
|---|---|
| Pilot cohort | Year 10 and Year 11 |
| Pilot format | Non-graded mock examination |
| Initial environment | Supervised school computer laboratory |
| Platform shape | APEX is a standalone examination platform |
| Student records and final academic results | Owned by Mnara |
| Examination versions, sittings, answers and monitoring | Owned by APEX |
| Mock result isolation | Mock results must be isolated from production report cards |
| Existing Mnara system | SafariStack-developed, Django/DRF, Angular, PostgreSQL |
| Operating country | Kenya |
| Privacy policy reference | Mnara's published privacy policy references the Kenya Data Protection Act 2019 |

## Boundary consequences

- The first pilot is **MOCK-only and staging-only**. APEX is **not connected to production report cards**, and no real student data or student-volunteer testing is allowed until the privacy/legal checklist (`docs/privacy/checklist.md`) is closed and signed off.
- Remote-home functionality is **out of scope** for the first pilot. Home-device distribution stays an OPEN survey item for future planning only.
- Lab network and edge configuration remain adaptable: no wired/Wi-Fi, UPS capacity, hardware count, OS/version, SEB install permission or staging interface is assumed. Development of the existing examination foundation continues without needing those unknown hardware details.
- Physical reliability, SEB compatibility and pilot readiness are **not claimed** until the corresponding checks in `docs/testing/seb-early-check.md` and `docs/testing/failure-harness.md` pass.
- Kenya / Kenya Data Protection Act 2019 is confirmed context for the legal review, **not** a completed DPIA, consent arrangement or named DPO sign-off. Items 1–10 in `docs/privacy/checklist.md` remain OPEN.

## Ownership split (confirmed)

| Domain | Owner |
|---|---|
| Student records, final academic results, production report cards | Mnara |
| Examination versions, sittings, answers, monitoring | APEX |

The staging-only mock boundary means APEX mock results do not enter Mnara's production result path. The staging environment and integration interface are still OPEN (§27 items 10 and 11), so no integration endpoint or data-transfer format is approved here.

## OPEN items (do not invent)

All items below remain **OPEN** in `docs/outreach/mnara-survey.md`; no hardware specification, candidate number or institutional permission has been assumed.

1. Exact Year 10 and Year 11 enrolment.
2. Working computer and webcam counts.
3. Computer operating systems and versions.
4. Wired versus wireless network.
5. UPS/generator capacity and runtime (including the switch).
6. Spare edge-server hardware.
7. Permission to install SEB and a trusted CA certificate.
8. Named invigilators and exception approvers.
9. Mock subjects and question formats.
10. Dedicated Mnara staging environment.
11. Approved integration interface, named data protection officer and APEX consent arrangements.
12. Student home-device distribution (future planning only).

Related: `docs/architecture/foundation.md`, `docs/outreach/mnara-survey.md`, `docs/privacy/checklist.md`, `docs/privacy/consent-process.md`, `docs/architecture/Examination-Platform-Architecture (1).md` §27.
