# Mnara infrastructure survey (§27) — confirmed vs OPEN

**Status: DRAFT message — not sent.** No Mnara contact address or messaging channel is configured in this workspace. Confirmed items below are established decisions from the Mnara §27 survey resolution (see `docs/decisions/013-mnara-pilot-boundary-and-survey-status.md`); they are not re-asked. All unknown items remain **OPEN** — no hardware specifications, candidate numbers or institutional permissions are assumed.

**To send:** use `docs/outreach/mnara-survey-email.txt` — the clean email body with all 12 remaining questions and no internal paths or tracker. Keep this file for your response tracker.

Source of questions: `docs/architecture/Examination-Platform-Architecture (1).md` §27.

## Confirmed (decisions, not assumptions)

| §27 topic | Confirmed |
|---|---|
| Pilot cohort | Year 10 and Year 11 |
| Pilot format | Non-graded mock examination |
| Initial environment | Supervised school computer laboratory |
| Platform shape | APEX is a standalone examination platform |
| Ownership | Mnara owns student records and final academic results; APEX owns examination versions, sittings, answers and monitoring |
| Result isolation | Mock results must be isolated from production report cards; first pilot is MOCK-only and staging-only, with no connection to production report cards |
| Existing Mnara system | SafariStack-developed: Django/DRF, Angular, PostgreSQL |
| Country / privacy law | Kenya; Mnara's published privacy policy references the Kenya Data Protection Act 2019 |

## Message (remaining OPEN questions only)

Subject: APEX Pilot 1 — remaining infrastructure and consent questions (Mnara)

Hello,

Thank you for confirming the pilot cohort (Year 10 and Year 11), the non-graded mock format, the supervised school computer laboratory, the ownership split, and the Kenya / Data Protection Act 2019 context. We have recorded these as decisions in `docs/decisions/013-mnara-pilot-boundary-and-survey-status.md`.

To finish readiness planning without assuming any hardware or permissions, we still need answers to the following. The first pilot remains MOCK-only and staging-only; no real student data or student-volunteer testing will occur until privacy and legal approval is complete, and remote-home functionality is not in scope.

1. Exact Year 10 and Year 11 enrolment (number of candidates per year/group).
2. Number of working lab computers, and how many have working webcams.
3. Operating system and version on each lab computer (and whether they are managed/imaged).
4. Wired or Wi-Fi connection between lab computers and the local edge machine.
5. Backup power and runtime, including the network switch (UPS capacity, generator, or none).
6. Spare machine available for the edge server.
7. Permission to install Safe Exam Browser and import a local trusted CA certificate on the lab machines.
8. Named invigilators and who can approve exceptions (for example a candidate who cannot use a camera).
9. Subjects and question formats for the mock assessment.
10. Whether a dedicated Mnara staging environment is available, and its details.
11. Approved integration interface (if any) for staging-only mock results, plus the named data protection officer and APEX consent arrangements / required approvals.
12. Devices students have at home (future planning only; not part of the first pilot).

In parallel, we have started the parent/guardian consent and child notice drafts (`docs/privacy/consent-process.md`) for school/legal/DPO review. We will not load names, rosters, student images, or real exam content, and will not run a dry run with student volunteers, until the privacy and legal checklist is closed and signed off.

Thank you,
[Name / SafariStack Solutions]

## Response tracker (§27 — all unknown items OPEN)

| # | Question | Status | Answer | Date / source |
|---|---|---|---|---|
| 1 | Exact Year 10 and Year 11 enrolment | **OPEN** | | |
| 2 | Working lab computers and webcam counts | **OPEN** | | |
| 3 | Computer operating systems and versions | **OPEN** | | |
| 4 | Wired versus wireless network | **OPEN** | | |
| 5 | UPS/generator capacity and runtime (incl. switch) | **OPEN** | | |
| 6 | Spare edge-server hardware | **OPEN** | | |
| 7 | Permission to install SEB and trusted CA certificate | **OPEN** | | |
| 8 | Named invigilators and exception approvers | **OPEN** | | |
| 9 | Mock subjects and question formats | **OPEN** | | |
| 10 | Dedicated Mnara staging environment | **OPEN** | | |
| 11 | Approved integration interface, named DPO, APEX consent arrangements | **OPEN** | | |
| 12 | Student home-device distribution (future planning only) | **OPEN** | | |

**Confirmed context (not OPEN):** Kenya; Kenya Data Protection Act 2019 referenced in Mnara's published privacy policy; SafariStack-developed Django/DRF + Angular + PostgreSQL Mnara system; standalone APEX platform; MOCK-only, staging-only, isolated from production report cards.
