# APEX
### Assessment, Protection, Examination & Experience

<p align="center">
  <img src="https://readme-typing-svg.demolab.com?font=JetBrains+Mono&weight=600&size=20&duration=3000&pause=900&color=2563EB&center=true&vCenter=true&width=750&lines=The+Examination+Integrity+Platform;Reliable+Digital+Examinations;Built+for+Trust%2C+Resilience+and+Integrity" alt="APEX animated introduction" />
</p>

<p align="center">
  <strong>A platform for delivering reliable examinations and protecting assessment integrity.</strong>
</p>

<p align="center">
  <img src="https://img.shields.io/badge/Status-Early%20Development-blue" alt="Development status" />
  <img src="https://img.shields.io/badge/License-Proprietary-red" alt="Proprietary license" />
  <img src="https://img.shields.io/badge/Architecture-Modular%20Monolith-64748b" alt="Architecture" />
  <img src="https://img.shields.io/badge/Privacy-First-16a34a" alt="Privacy first" />
</p>

---

## Overview

APEX is an examination integrity platform being developed to support secure, reliable digital assessments in supervised computer laboratories and, eventually, remote examination environments.

It is designed around a fundamental principle:

**An examination system must protect the integrity of an assessment without compromising the candidate's ability to complete it.**

APEX brings together examination delivery, answer persistence, session management, monitoring, technical event reporting, and human-led integrity review under one platform.

It is being developed as a standalone system that can integrate with existing Student Information Systems (SIS) and Learning Management Systems (LMS), beginning with Mnara.

## What APEX is being built to do

- Deliver and manage digital examinations.
- Maintain reliable answer saving and recovery.
- Support supervised laboratory examinations and future remote examinations.
- Monitor examination-session and device health.
- Record technical events separately from integrity observations.
- Provide invigilators with examination-session visibility.
- Support evidence-based, human-led examination investigations.
- Integrate with existing school and education platforms.

## Development status

<blockquote>
  APEX has an implemented examination foundation. Core contracts, answer durability, edge-to-central synchronization, and automated failure testing are in place. Real-world hardware validation, privacy approval, and pilot features remain outstanding.
</blockquote>

| Component | Status |
|---|---|
| Shared API contracts and schemas | Implemented |
| Go and TypeScript contract validation | Implemented |
| Answer durability core | Implemented |
| SQLite edge persistence | Implemented |
| Edge-to-central outbox | Implemented |
| Candidate answer journal | Implemented |
| Automated failure harness | Implemented |
| SEB early-check protocol and page | Implemented |
| Physical power-loss verification | Pending |
| Real Safe Exam Browser validation | Pending |
| Python camera prototype | Deferred |
| Examination authoring interface | Not built |
| Invigilator dashboard | Not built |
| AI analysis and observations | Deferred |
| Investigation and evidence management | Not built |
| Home examination mode | Future milestone |

Full item-by-item checklist from the foundation through Pilot 1 and later milestones — marking done, partial, stub, simulated-only, gated/deferred and external items: [`docs/project-checklist.md`](docs/project-checklist.md).

**Scope:** the current milestone stops at §23 of `docs/architecture/Examination-Platform-Architecture (1).md` v0.2. Synthetic data only; no real student data.

**Important:** Passing automated tests does not establish that APEX has passed physical hardware tests or is ready for live examinations.

## Architecture

APEX follows a modular architecture with a Go examination core, TypeScript candidate interface, Python analysis components planned for later milestones, and separate edge and central deployment roles.

```mermaid
flowchart TB
    subgraph Candidate["Candidate Environment"]
        UI["Candidate Examination Client"]
        JOURNAL["Local Answer Journal"]
        SEB["Safe Exam Browser"]
        UI --> JOURNAL
        UI --> SEB
    end

    subgraph Edge["School Laboratory Edge"]
        API["Go Examination Core"]
        DB[("SQLite")]
        OUTBOX["Synchronization Outbox"]
        API --> DB
        DB --> OUTBOX
    end

    subgraph Central["Central Platform"]
        CENTRAL["Central Go Services"]
        PG[("PostgreSQL")]
        INTEGRATION["External Integrations"]
        CENTRAL --> PG
        PG --> INTEGRATION
    end

    subgraph Future["Future Components"]
        MONITOR["Monitoring Services"]
        AI["Python Analysis Workers"]
        REVIEW["Human Review"]
    end

    UI --> API
    OUTBOX --> CENTRAL
    API -.-> MONITOR
    MONITOR -.-> AI
    AI -.-> REVIEW
```

The edge deployment is intended to allow a provisioned laboratory examination to continue during an internet outage, with synchronization to the central platform when connectivity returns.

The actual offline and recovery guarantees remain subject to hardware validation.

## Technology

| Technology | Responsibility |
|---|---|
| Go | Examination core, APIs, durability and synchronization |
| TypeScript | Candidate-facing application and shared contracts |
| Python | Planned computer-vision and analysis components |
| SQLite | Local edge persistence |
| PostgreSQL | Central data persistence |
| Safe Exam Browser | Candidate examination environment, subject to compatibility testing |

The technology choices are deliberate. Each component has a defined responsibility, and modules communicate through versioned contracts.

## Answer durability

Answer reliability is a foundational part of APEX.

The system distinguishes between three important states:

```text
CANDIDATE JOURNAL
       |
       v
EDGE ACKNOWLEDGED
       |
       v
CENTRAL SYNCHRONIZED
```

- **Candidate journal:** The candidate's latest answer operation has been recorded locally.
- **Edge acknowledged:** The edge server has committed the operation and acknowledged it.
- **Central synchronized:** The central platform has received and committed the operation.

APEX must never display a successful save or submission confirmation without the corresponding verified acknowledgement.

The durability implementation includes:

- Full-value answer operations.
- Monotonic sequence numbers.
- Epoch-based session transfers.
- Duplicate request handling.
- Conflict quarantine.
- Idempotent submission.
- Canonical submission receipts.
- Commit-before-acknowledgement.
- Edge-to-central synchronization.

## Examination integrity

APEX is designed around the separation of technical failures, automated observations, and human decisions.

```mermaid
flowchart LR
    EVENT["Technical Event"] --> LOG["Event Record"]
    SIGNAL["Automated Observation"] --> POLICY["Risk Assessment"]
    POLICY --> REVIEW["Human Review"]
    REVIEW --> FINDING["Human Finding"]
```

A camera disconnect, network outage, or device failure is a technical event. It is not automatically evidence of misconduct.

Future monitoring and AI components may help identify conditions requiring human attention. They will not independently declare a candidate guilty of misconduct.

## Privacy and security

Privacy and security are architectural requirements, not features to add at the end.

Current design principles include:

- Collect only information necessary for the examination.
- No candidate images are saved or transmitted in the initial pilot design.
- No default continuous audio or video recording.
- Monitoring failures must not prevent candidates from answering or submitting.
- Technical failures must not automatically count against candidates.
- Examination events and staff actions must be auditable.
- Access must be controlled and institution-scoped.
- Mock examination results must remain isolated from production academic records.

Privacy/legal approval, the DPIA, consent arrangements, retention policy, and related institutional requirements remain open gates before real student data can be used.

## Safe Exam Browser

APEX intends to integrate with official Safe Exam Browser clients rather than immediately building a custom lockdown browser.

The early-check implementation includes:

- HTTPS readiness checks.
- Browser Exam Key / Config Key verification.
- Camera permission testing.
- Camera stream shutdown after permission verification.
- No image capture or storage during the early check.

The Config Key check verifies `X-SafeExamBrowser-ConfigKeyHash = SHA256(requestURL + Config Key)`, or the SEB 3.3.2+ Windows JS API value `SafeExamBrowser.security.configKey` against the exact page URL it was calculated from (`X-Apex-SEB-Config-Key` + same-origin `X-Apex-SEB-Page-URL`). No user-agent string is accepted.

The check page also compares `localStorage` with IndexedDB `durability: 'strict'` by writing the same known token and entries to both stores and reporting exact survival plus the write-to-interruption delay (see `docs/testing/seb-early-check.md`).

Compatibility with the school's actual devices, operating systems, SEB versions, and configuration remains unverified.

## Current testing

The project includes automated tests for important failure scenarios, including:

- Internet interruption.
- Candidate disconnection.
- Answer replay and duplicate handling.
- Submission retries.
- Edge service restart.
- Session transfer between candidate machines.
- Deadline finalization.
- Late answer quarantine.
- Synchronization conflicts.
- Operator close verification.

The Go backend build and tests, along with candidate application tests and TypeScript type checking, have been reported as passing locally.

### Run tests and local services

```powershell
# Go contracts + durability harness (G1-G5, G7-G10 + Config Key/operator close extras)
cd backend; go build ./...; go test ./... -count=1

# TypeScript shared fixtures, file survival, and browser probe checks
cd apps/candidate-web; npm install; npm test; npm run typecheck

# Terminal 1 - stub central (synthetic only)
cd backend
go run ./cmd/central -auth-token test-central-token -db data/central.sqlite

# Terminal 2 - edge
go run ./cmd/edge -staff-token test-staff-token `
  -central-url http://127.0.0.1:8081 -central-token test-central-token `
  -seb-config-key <config-key-digest> -db data/edge.sqlite
```

Use `-tls-cert` / `-tls-key` for HTTPS in real SEB, with `-seb-config-key` set to the 64-character Config Key from SEB Config Tool. Private keys and `.seb` configs must stay outside this repository. Full Windows laptop certificate + SEB setup, kiosk-mode kill/hard power-off instructions, and the localStorage vs IndexedDB strict survival check are in `docs/testing/seb-early-check.md`; automated survival reports run with `npm test` in `apps/candidate-web` (`test/seb-survival.test.ts`, `test/seb-probe.test.ts`).

`npm audit` reports 0 vulnerabilities after upgrading the devDependency `vitest` to `5.1.2` (previously 3 dev-only advisories in `vitest`, `@vitest/mocker`, `tinypool`; none shipped to the candidate page). See `docs/testing/npm-audit.md`.

### Validation still required

| Validation | Current position |
|---|---|
| Real SEB examination environment | Pending |
| Physical power-cut recovery | Pending |
| Actual disk flush behavior | Pending |
| School network and edge hardware | Pending |
| Privacy and legal approval | Pending |
| Mnara infrastructure survey | Confirmed context recorded; hardware, permissions and contacts OPEN (`docs/outreach/mnara-survey.md`) |

Blocking gates before student data or a dry run: real SEB HTTPS survival check on a Windows laptop, physical Q1 hard power-off verification, and the privacy/legal checklist in `docs/privacy/checklist.md` (DPIA, legal assessment, guardian consent, no-camera option, controller/processor roles, retention, access/deletion, incident contact).

## Initial pilot direction

Confirmed decisions (ADR 013): the first pilot is a **non-graded mock** for **Year 10 and Year 11** in a **supervised school computer laboratory**. APEX is a standalone examination platform; Mnara owns student records and final academic results, while APEX owns examination versions, sittings, answers and monitoring. Mnara operates in Kenya and its published privacy policy references the Kenya Data Protection Act 2019. The existing Mnara system is SafariStack-developed (Django/DRF, Angular, PostgreSQL).

The first pilot is **MOCK-only and staging-only**. Mock results must remain isolated from production report cards, and APEX is not connected to production report cards. Remote-home functionality is out of scope for the first pilot. Lab network and edge configuration stay adaptable while enrolment, hardware counts, OS, power backup, SEB install permission, staging environment, integration interface, named invigilators and consent/DPO contacts remain OPEN (`docs/outreach/mnara-survey.md`).

The pilot must pass its reliability, security, privacy, and operational gates before any live graded examination is considered. No physical reliability, SEB compatibility or pilot readiness is claimed until the corresponding tests pass.

## Repository structure

```text
APEX/
├── apps/
│   └── candidate-web/       # TypeScript contracts, journal, SEB check page + probe
├── backend/                 # Go edge + stub central, durability core, failure harness
├── contracts/
│   ├── schemas/v1/          # JSON Schema 2020-12 wire contracts (single source)
│   ├── fixtures/v1/         # Shared valid/invalid cases and canonical hash vectors
│   └── README.md            # Canonical answer hash v1 and dedup keys
├── docs/
│   ├── architecture/        # Examination-Platform-Architecture (1).md, foundation.md
│   ├── decisions/           # ADRs
│   ├── privacy/checklist.md
│   └── testing/             # failure-harness.md, seb-early-check.md, npm-audit.md
└── README.md
```

This is a high-level view of the current foundation, not a claim that every planned module or directory has been implemented.

## Development principles

1. Reliability before monitoring.
2. No acknowledged answer should be lost.
3. Technical failure is not misconduct.
4. Human beings make final integrity decisions.
5. Monitoring must never compromise examination delivery.
6. Data collection must be proportionate and privacy-conscious.
7. Contracts define module boundaries.
8. Automated test results must not be confused with real-world validation.

## Project ownership

APEX is developed and maintained by **SafariStack Solutions**.

It is proprietary software. Access to this repository does not grant permission to copy, modify, redistribute, sublicense, or commercially use the software without prior written authorization.

All rights reserved.

---

<p align="center">
  <strong>APEX</strong><br/>
  Assessment. Protection. Examination. Experience.
  <br/><br/>
  <sub>Built by SafariStack Solutions</sub>
</p>
