# Examination and Integrity Platform: Architecture

**Product name:** Apex
**Version:** 0.2 (draft for review)
**Date:** 25 December 2026
**First pilot:** Mnara School, Year 10 and Year 11, non-graded mock in a supervised lab

## How to read this document

| Label | Meaning |
|---|---|
| **Decided** | Agreed. Changing it needs a written decision record. |
| **Proposed** | Recommended here, not yet agreed. |
| **Unproven** | Depends on a test that has not been run. |
| **Open** | Needs information or a decision. |

This describes the whole platform but builds only what the pilot needs. Sections marked *Later* fix boundaries, not implementation.

---

## 1. Purpose and scope

We are building a standalone platform that delivers examinations and protects their integrity, in a school lab or at home, and integrates with existing school management systems, starting with Mnara.

**In scope:** exam delivery, sittings, answer durability, candidate runtimes, monitoring, AI-assisted observations, evidence, human investigation, administration, audit and integrations.

**Out of scope:** student records, timetabling, report cards (Mnara owns these), a custom lockdown browser, and automated misconduct verdicts.

## 2. Principles (Decided)

1. **Never lose acknowledged work.** Exam reliability comes before monitoring.
2. **Technical failure is not misconduct.** Power, network and camera failures are recorded as technical events and never count against a student by default.
3. **Humans decide.** Software reports observations. People record findings.
4. **Monitoring cannot break the exam.** If any monitoring component fails, answering and submitting still work.
5. **Collect the minimum.** No recording and no saved frames unless a written policy enables it.
6. **Never claim more than we know.** "Saved", "submitted" and "camera working" are shown only when verified.
7. **Modules meet at contracts.** Capture, runtime and transport can be replaced without rewriting exam logic.

## 3. Requirements

### 3.1 Functional

| ID | Requirement | Pilot 1 |
|---|---|---|
| F1 | Author, version and publish exams | Basic |
| F2 | Assign candidates and schedule sittings | Yes |
| F3 | Authenticate candidates, including without internet | Yes |
| F4 | Save, recover and submit answers | Yes |
| F5 | Show live sitting status to invigilators | Yes |
| F6 | Report camera health | Yes |
| F7 | Produce face and head-pose observations | Experiment only |
| F8 | Store and review evidence | Later |
| F9 | Manage cases, decisions and appeals | Later (pilot uses an incident log) |
| F10 | Transfer results to Mnara | Export file and stub receiver only |

### 3.2 Quality targets

| ID | Target | Status |
|---|---|---|
| Q1 | Power loss on a candidate computer loses nothing typed more than 5 seconds before the cut | Unproven |
| Q2 | Camera disconnection is visible to the invigilator within 10 seconds | Unproven |
| Q3 | A lab sitting needs no internet once provisioned | Unproven |
| Q4 | 1,000 concurrent candidates across the platform | Later; needs load testing |
| Q5 | Retried requests never create duplicate answers or submissions | Proposed |

Q1 applies while the lab network and edge server are healthy. A computer that is cut off from the edge server holds newer answers only locally, and no design can move them to another machine after it loses power.

## 4. System context

```mermaid
flowchart LR
    Teacher[Teacher / exam admin] --> Central
    Candidate --> Runtime[Candidate runtime]
    Invigilator --> Edge
    Reviewer --> Central
    Operator[Platform operator] --> Central
    Mnara[Mnara school system] <--> Central[Central platform]
    Runtime -->|lab| Edge[Lab edge server]
    Edge <-->|when internet is available| Central
    Runtime -->|remote, later| Central
```

## 5. Environments and policy

`SUPERVISED_LAB` and `REMOTE_HOME` are **policy presets**. Code reads individual settings and never branches on the preset name.

| Setting | Lab preset | Home preset (later) |
|---|---|---|
| `secure_browser_required` | yes | yes |
| `camera` | health only | health, more by policy |
| `microphone` | off | decided per exam |
| `invigilation` | in person | remote |
| `recording` | off | off unless justified |
| `delivery` | edge server | central |
| `device_transfer_approval` | invigilator | remote proctor |

Each sitting stores a **snapshot** of its policy and policy version, so later edits do not rewrite history. A candidate may have an approved exception, such as no camera.

## 6. Architecture overview

### 6.1 Style (Decided)

A modular monolith in Go, with separate Python analysis workers. The central platform and the edge server are two builds from one codebase, sharing the sitting, answer and event logic.

```mermaid
flowchart TB
    subgraph LabPC[Candidate computer, Safe Exam Browser]
        UI[Exam page]
        J[Local answer journal]
        CM[Camera health monitor]
        UI --> J
    end
    subgraph EdgeBox[Lab edge server]
        ED[Delivery and sittings]
        EA[Answer store]
        EE[Event log]
        ID[Invigilator dashboard]
        OB[Outbox]
    end
    subgraph CentralSys[Central platform]
        AU[Authoring]
        SI[Sittings and results]
        AD[Administration and audit]
        IN[Integrations]
        PG[(PostgreSQL)]
    end
    UI --> ED
    J --> EA
    CM --> EE
    EA --> OB
    EE --> OB
    OB --> SI
    AU -->|signed exam package| ED
    IN --> Mnara[Stub staging receiver]
```

### 6.2 Modules

Each module owns its data. Others use its interface and never its tables.

| Module | Responsibility | Owns | Where |
|---|---|---|---|
| `identity` | Staff and candidate authentication, roles | accounts, credentials, roles | Central; subset on edge |
| `tenancy` | Institutions and isolation | institutions, memberships | Central |
| `examinations` | Authoring, versions, publishing | exams, questions, versions, answer keys | Central |
| `scheduling` | Assignments, sessions, packages | assignments, exam sessions | Central |
| `sittings` | State, timer, device binding, transfer | sittings, epochs, time grants | Edge in lab; central for remote |
| `answers` | Durable saves and submission | answer operations, receipts | Same as sittings |
| `events` | Ingest and order technical events | event log | Edge and central |
| `monitoring` | Capability health and observations | capability state | Edge and central |
| `risk` *(later)* | Combine observations into signals | risk signals | Central |
| `investigations` *(later)* | Cases, findings, appeals | cases, decisions | Central |
| `evidence` *(later)* | Provenance, access, retention | evidence metadata | Central |
| `results` | Marking and release | marks, result batches | Central |
| `integrations` | School system adapters | mappings, transfer log | Central |
| `audit` | Append-only record of sensitive actions | audit events | Edge and central |

**Sessions and sittings:** an *exam session* is a scheduled occasion. A *sitting* is one candidate's attempt within it.

## 7. Candidate runtime

### 7.1 Runtime contract (Proposed)

The platform depends on this contract, not on a particular browser.

| Capability | Meaning |
|---|---|
| `describe()` | Runtime name, version, operating system, capabilities |
| `verify()` | Evidence that the runtime is configured as required |
| `journal` | Keep unsent answer operations |
| `camera` | Permission, health and frames |
| `report()` | Send technical events |

Adapters: **SEB** (pilot), plain web (development only), first-party desktop (only if tests show a gap).

### 7.2 Safe Exam Browser (Decided: official client, subject to testing)

- **Verification:** the server checks SEB's Config Key, sent as a request header or read through SEB's JavaScript API, depending on version and web view. A user-agent string is never accepted. This confirms configuration; it is not proof that the computer is trustworthy, so server-side authorization still applies.
- **Camera:** SEB configuration has settings to allow web pages to use the camera. **Unproven** on Mnara's machines and versions.
- **Local storage:** SEB settings can clear the browser cache and local storage when it starts or quits. The pilot configuration must be tested so the journal survives a restart. The journal is a convenience; the edge server is the recovery point.
- **Secure context:** browsers expose the camera only to secure pages, such as HTTPS. See section 10.2.
- **Platforms:** SEB supports Windows, macOS and iOS, not Android or ChromeOS. This does not affect the lab if it runs Windows, but it matters for home exams.

Pin one SEB version and one configuration for each sitting.

## 8. Domain model

```mermaid
erDiagram
    INSTITUTION ||--o{ EXAM : owns
    EXAM ||--o{ EXAM_VERSION : has
    EXAM_VERSION ||--o{ EXAM_SESSION : scheduled_as
    EXAM_SESSION ||--o{ SITTING : contains
    CANDIDATE ||--o{ SITTING : takes
    SITTING ||--o{ ANSWER_OP : records
    SITTING ||--o| SUBMISSION : ends_with
    SITTING ||--o{ EVENT : produces
```

Rules:

- UUIDs for externally referenced records, UTC timestamps, and tenant scope on all institution data.
- Published exam versions are immutable. A sitting keeps the version it started with.
- Observations, risk signals and human findings are separate records.
- `assessment_class` (`MOCK` or `LIVE`) is set when the session is created and cannot be changed.

## 9. States

### 9.1 Sitting

Connectivity is **not** a sitting state. A student can be active and disconnected at the same time, so connection health is a separate field.

```mermaid
stateDiagram-v2
    [*] --> SCHEDULED
    SCHEDULED --> CHECKING: candidate authenticates
    CHECKING --> ACTIVE: checks pass or exception approved
    ACTIVE --> SUSPENDED: invigilator pauses
    SUSPENDED --> ACTIVE: invigilator resumes
    ACTIVE --> SUBMITTED: receipt issued
    ACTIVE --> TIME_EXPIRED: deadline reached
    TIME_EXPIRED --> SUBMITTED: server finalizes saved answers
    ACTIVE --> TERMINATED: authorized person, with reason
    SCHEDULED --> CANCELLED
```

- Connection: `ONLINE`, `STALE` (no heartbeat for 10 seconds), `OFFLINE`.
- Central sync: `PENDING`, `SYNCED`, `CONFLICT`.

Only the server changes state.

### 9.2 Case (Later)

`OPEN → UNDER_REVIEW → AWAITING_RESPONSE → DECIDED → APPEALED → RECONSIDERED`, with `NEEDS_EVIDENCE` as a loop from review. Every decision records reviewer, time, evidence, reasoning and policy version.

## 10. Lab design

### 10.1 Edge server (Proposed)

A dedicated machine on the lab's wired network runs one Go service with an embedded SQLite database. It serves the exam page, holds the recovery copy of answers, runs the timer and shows the invigilator dashboard.

**Before the exam**, while internet is available, it receives a signed package containing:

- exam version and media (answer keys stay central)
- candidate list and one-time sitting codes
- invigilator accounts
- policy snapshot and SEB configuration

The package is encrypted at rest and released when an authorized invigilator starts the session. A readiness check must pass before students enter.

**During the exam**, nothing requires the internet.

### 10.2 HTTPS on a network without internet (Unproven)

The exam page needs HTTPS for camera access, and lab computers must trust the certificate.

| Option | Cost |
|---|---|
| School-specific certificate authority installed on lab computers (**proposed for pilot**) | Manual setup; the authority's private key must be kept off the edge server |
| Publicly trusted certificate on a domain that resolves to the edge server | Needs renewal and local name resolution without internet |

Do not work around this by disabling certificate checks.

### 10.3 Time

The edge server is the time authority during a sitting. It stores deadlines durably, so a restart does not reset them. Client clocks are recorded but not trusted. Lost time is restored by an invigilator grant, which is logged with a reason.

## 11. Answer durability protocol

This is the most important part of the system.

### 11.1 Operation

```json
{
  "sitting_id": "uuid",
  "epoch": 1,
  "seq": 42,
  "question_id": "uuid",
  "value": "full current answer",
  "client_time": "2026-12-25T06:00:00Z"
}
```

- Each operation carries the **full answer** to one question, so resending it is harmless.
- `seq` increases by one for each operation in a sitting and epoch.
- `epoch` increases only when a sitting moves to a different client.
- A repeated `(sitting_id, epoch, seq)` with identical content is ignored. With different content it is rejected, logged and quarantined.

### 11.2 Save

1. On each change, the client writes the operation to its local journal.
2. It sends at least once a second while the student types (**Proposed**, leaving margin inside the 5-second target).
3. The edge server commits to disk, then acknowledges the highest continuous `seq`.
4. The page shows **Saved** only up to that acknowledgement, otherwise **Not saved yet**.
5. Unacknowledged operations are retried in order, with randomized backoff so a whole lab does not retry at once.

The edge database must be configured to flush on commit. The power test also has to establish that the disk honors it.

### 11.3 Resume and transfer

- After a restart, the client first asks the server for the highest committed `seq`, replays journal entries above it, then numbers new operations after the highest of either.
- "Same client" is proven by a client token that survived the restart. Without it, the restart is treated as a transfer, with invigilator approval and a new epoch. **Wave 1 clarification (implemented at synthetic scope):** this surviving token is the opaque per-device `device_credential` issued once by `POST /api/v1/sittings/authenticate` (stored on edge only as a SHA-256 hash in `device_credentials` bound to `(sitting_id, epoch)`; kept by `DurableJournal` in `snapshot.client_token` in `localStorage` key `apex.journal.v1.<sitting_id>` and sent in the `X-Device-Credential` header on sync/answers/submit/events — never in body `client_token` as an authenticator). Re-entering the sitting code after issuance is refused (`403 TRANSFER_REQUIRED`), an unknown/absent credential gets `403 FORBIDDEN`, and only invigilator `POST /sittings/{id}/transfer` revokes the old credential and issues a new epoch + credential.
- Moving to another computer requires invigilator approval. The server raises the epoch and rejects the old one.
- Rejected operations from an old epoch are kept in a quarantine log for a person to inspect. They never overwrite newer work.

### 11.4 Submit

1. The client sends `submit` with its final `seq`.
2. The server confirms it holds every operation up to that number.
3. It commits the submission and returns a receipt containing a hash of the answers.
4. Only then does the page show **Submitted**. Until then it shows **Not yet received**.

**At the deadline**, the server finalizes what it has saved. Answers that arrive later from a client that was offline are kept in the quarantine log, not discarded. An invigilator reviews them and can accept them, with a recorded reason. The student's page shows that they are awaiting review.

`submit` is idempotent. If the internet is down but the edge server is healthy, the submission is received by the school server, and the dashboard shows **Awaiting central sync**.

### 11.5 Sync to central

The edge writes changes and an outbox entry in one transaction. A sender delivers them over an authenticated connection. Central stores answer operations, events, submission receipts and quarantined operations. It deduplicates answers by `(sitting_id, epoch, seq)` and events by `event_id`; the same key with different content is a conflict, never an overwrite. It acknowledges only after committing. The answer hash has one canonical definition with shared test fixtures. The edge keeps its copy until central confirms matching submission hashes and an operator closes the session.

## 12. Failure behavior

| Failure | Candidate sees | System does | Residual risk |
|---|---|---|---|
| Internet down | Nothing changes | Queues for central | None to the sitting |
| One computer loses LAN | Not saved yet | Journals locally, retries; invigilator sees stale | Power loss now loses unsent work on transfer |
| Computer loses power | Resumes after approval | Restores from edge | Up to 5 seconds |
| SEB crashes | Relaunch and resume | Same as above | As above |
| Camera fails | A notice; exam continues | Technical event and alert | No camera observations |
| Edge service restarts | Brief Not saved yet | Reloads from disk; clients retry | Unproven until tested |
| Edge disk fails | Exam stops or continues unsaved | Invigilator switches to paper | **Single point of failure**, accepted for a mock only |
| Switch or edge loses power | Not saved yet everywhere | Needs backup power | Without it, sitting halts |

Before any graded exam, the single edge server must be addressed, with a tested standby or continuous copy to a second machine.

## 13. Monitoring

### 13.1 Capability model

Each capability has an identifier, supported platforms, permission, configuration, health state (`OK`, `DEGRADED`, `FAILED`, `NOT_PERMITTED`, `EXEMPT`) and event stream.

### 13.2 Camera module

Two implementations share one contract.

```text
Frame source  ->  Analyzer  ->  Observations
```

| Piece | Purpose |
|---|---|
| Python module (first prototype) | Learn camera behavior, develop detection, test with recorded video |
| In-page monitor (pilot runtime) | Camera health inside SEB, with no Python on student computers |

**Frame contract:** `source_id`, `frame_seq`, `captured_at`, monotonic timestamp, width, height, pixel format, image data.

**Python sources:** webcam and video file. An analyzer must not know which it is reading.

**Health observations:**

| Event | Initial detection rule (tune by testing) |
|---|---|
| `camera_started` | First frame received |
| `camera_disconnected` | Track ends or device disappears |
| `camera_frozen` | No new or changing frame for 5 seconds |
| `camera_dark` | Very low brightness for 5 seconds |
| `camera_unavailable` | Permission refused, device busy or missing |
| `camera_recovered` | Healthy frames resume |

A monitor that stops reporting is itself an alert. Heartbeat loss is judged by the server.

**Python module is done when it:**

- runs for one hour without memory growth
- detects unplugging, a frozen feed and a camera already in use
- recovers on reconnect without restarting
- reports measured frames per second and resolution
- releases the camera after normal exit or error
- passes repeatable tests from video files
- saves no frames unless a developer explicitly asks for it

In pilot 1, **no images leave the candidate computer**.

### 13.3 AI analysis (Later, experiment during pilot)

Order: face presence, multiple people, head pose, obstruction. No facial recognition. Audio needs a separate review.

Each observation records type, time, duration, confidence and model version. Signals need persistence over time, never one frame. Looking away is not evidence of misconduct. No observation terminates or penalizes a sitting.

**Open:** where inference runs. Candidates are the candidate computer, the lab edge server and central workers. At one frame a second, 1,000 candidates means 1,000 frames each second if central. Benchmark on real hardware before deciding.

Test detection with consenting adults or staff first, across varied lighting, skin tones, glasses, head coverings and camera positions. Report false positives and misses before any observation reaches an invigilator.

## 14. Events

### 14.1 Envelope

```json
{
  "event_id": "uuid",
  "event_type": "camera_disconnected",
  "schema_version": 1,
  "category": "technical",
  "institution_id": "uuid",
  "exam_session_id": "uuid",
  "sitting_id": "uuid",
  "epoch": 1,
  "source": "candidate_runtime",
  "occurred_at": "2026-12-25T06:00:00Z",
  "received_at": "2026-12-25T06:00:01Z",
  "payload": {}
}
```

`category` is `technical`, `lifecycle`, `observation` or `staff_action`. There is no `violation` category.

Delivery may be delayed, duplicated or out of order. Versioned JSON Schema files are the source of truth for wire messages, with compatibility tests in Go and TypeScript first and Python when it consumes them. **Proposed:** validate incoming data at runtime against shared valid and invalid fixtures, and keep and flag unknown schema versions instead of dropping them.

### 14.2 Observation, signal, finding

| Record | Created by | Meaning |
|---|---|---|
| Observation | Software | What was detected |
| Risk signal | Policy rules | Why someone might look |
| Finding | Authorized person | What was concluded, and why |

## 15. Interfaces

| Endpoint (under `/api/v1`) | Use | Foundation implementation & auth status (Wave 1, 2026-12-29) |
|---|---|---|
| `POST /sittings/authenticate` | Start with sitting code | Implemented (edge HTTP): SEB Config Key check; offline code lookup with edge-clock `deadline_at` and non-terminal checks; returns 6 keys incl. one-time `device_credential`; replay -> 403 `TRANSFER_REQUIRED`. Package-signed codes not yet built. |
| `GET /sittings/{id}` | State, content, saved answers | Implemented (`SyncState`): SEB Config Key + active `X-Device-Credential` required; returns state/answers/receipt (`sitting-sync-state`). Question/exam **content** delivery is **not** in `sitting-sync-state` yet (gated). |
| `POST /sittings/{id}/answers` | Batch of answer operations | Implemented: SEB Config Key + `X-Device-Credential` (`answer-batch` -> `answer-ack`); stale known credential quarantined with `TRANSFER_REQUIRED`/`stale_*` and no overwrite; unknown credential 403. |
| `POST /sittings/{id}/submit` | Submit and receive receipt | Implemented: SEB Config Key + active `X-Device-Credential` and `ack_seq >= final_seq` (`submit-request` -> `receipt`); idempotent by `sitting_id`. |
| `POST /sittings/{id}/events` | Technical events and heartbeat | Implemented: SEB Config Key + `X-Device-Credential`; S-03 tenant/session/sitting mismatch -> whole-batch 400 rollback; unknown `schema_version` (matching/omitted tenant fields) quarantined verbatim; no `violation` category. |
| `POST /sittings/{id}/transfer` | Invigilator approves a new client | Implemented on edge: named `invigilator` `X-Staff-Token` + `X-Staff-ID` (or matching body `staff_id`) and non-blank `reason`; returns `transfer-response` (`staff_id`, `reason`, non-secret `client_token` ref, one-time `device_credential`); `staff_audit` written. |
| `GET /exam-sessions/{id}/status` | Dashboard snapshot | **Not implemented** (pilot/dashboard scope, gated). Also on edge: `POST /edge/sessions/{id}/close` and `/purge` (operator role + reason, `staff_audit`), `POST /edge/sync/now` (staff role), `GET /healthz`, `/seb-check`. `Finalize` is domain-only (no HTTP route). |
| `POST /edge/sync` | Edge to central | Implemented on central stub (SQLite, not yet PostgreSQL): bearer `AuthToken` + per-device HMAC-SHA256 (`X-Edge-Device-ID`/`X-Edge-Timestamp`/`X-Edge-Signature`, `<=5 min` skew, active `edge_devices` row) + HTTPS in non-dev mode; body `sync-batch` -> `sync-ack` (per-item isolation, `sync_id` 409 reuse protection, `invalid_payload` on transfers carrying `device_credential` or missing `staff_id`/`reason`). Also on central: `GET /api/v1/inspect/sittings/{id}` (bearer or named staff `X-Staff-Token`, audited in `audit_log`). |
| `POST /integrations/results` | Controlled result transfer | **Not implemented** (gated MOCK export/stub receiver only, ADR 008). |

REST for commands and queries; WebSocket for dashboard updates, with polling as a fallback.

## 16. Invigilator dashboard

One row per candidate: name, seat, sitting state, connection, last saved time, camera health, time remaining, central sync. Problems sort to the top.

Actions: approve an exception or transfer, grant time, pause, add an incident note, end a sitting with a reason. All are audited.

Technical alerts use neutral wording such as "Camera disconnected".

## 17. Mnara integration

| Data | System of record |
|---|---|
| Students, classes, enrolment | Mnara |
| Questions, exam versions, sittings, answers | Exam platform |
| Final academic results and report cards | Mnara |

- Teachers author in the exam platform. Mnara supplies the roster (file import is enough for the pilot).
- Integration goes through a generic adapter, so other school systems can connect.
- **No live transfer until Mnara's interface is known.** The platform produces an export file (candidate ID, exam version, saved answers, objective marks, `MOCK` label) and tests the adapter against a stub staging receiver. It refuses to send `MOCK` results to production.
- Objective items are marked automatically in the exam platform. Written answers are left unmarked.
- Transfers are idempotent, approved by a named staff member and logged.
- **Unproven:** what integration interface Mnara currently offers.

## 18. Security

### 18.1 Threats

| Threat | Control |
|---|---|
| Student impersonates another | One-time codes issued in person; seat check |
| Second login or stale machine | One active epoch per sitting |
| Tampered client | Server-side rules; SEB Config Key check |
| Student reaches dashboard or other answers | Separate staff authentication; per-sitting authorization |
| Exam content leaks early | Encrypted package, released at start |
| Edge server stolen | Disk encryption, locked location, data removed after confirmed sync |
| Traffic read or altered on LAN | HTTPS everywhere |
| Forged or repeated sync | Device identity, signatures, idempotency keys |
| Staff misuse | Least privilege, MFA on central privileged accounts, audit log |
| Cross-institution access | Tenant checks in the server and isolation tests |

A camera cannot show that a candidate is alone or has no other device. We say so to schools.

## 19. Privacy and children

Year 10 and 11 students are normally under 18.

Kenya's Data Protection Act (section 33) requires parent or guardian consent before processing a child's personal data, including images, and processing that serves the child's best interests. **Open:** confirm Mnara's jurisdiction and have a data protection lawyer review the pilot.

Development and testing use synthetic data only. No student data, including names, rosters or images, until this checklist is complete. This gate covers the dry run with student volunteers and all later stages. Camera development uses consenting adults, with no frames saved by default. The jurisdiction check, impact assessment and consent process start now, alongside the build.

Before any student data:

- [ ] Data protection impact assessment
- [ ] Plain-language notice for parents and students
- [ ] Recorded guardian consent, and agreement from students
- [ ] A no-camera option with no disadvantage
- [ ] Named data controller and processor roles
- [ ] Retention period for each data type
- [ ] Access list and a process for access, correction and deletion requests
- [ ] Incident response contact

**Proposed retention for the mock:** no images stored; technical events and answers deleted or de-identified 90 days after the pilot review; development uses synthetic data.

## 20. Remote home examinations (Later)

The sitting, answer and event contracts are unchanged. Delivery moves to central, and the home computer's journal becomes the only protection during an internet outage.

Must be answered first:

- What devices do families have? Android-only households cannot use SEB.
- What are bandwidth and data costs?
- How much offline working is allowed, and can SEB support it?
- How is identity checked without an invigilator?
- What is recorded when family members appear on camera?
- How many candidates can one remote proctor supervise?

Live video would use WebRTC through an established media server. Retained clips would go to S3-compatible object storage with checksums, restricted access and expiry. Neither is built for pilot 1.

## 21. Technology and deployment

| Concern | Pilot 1 | Later |
|---|---|---|
| Core and edge | Go | Same |
| Web interfaces | TypeScript | Same |
| Vision | Python prototype | Separate workers |
| Edge storage | SQLite | Standby or replica |
| Central storage | PostgreSQL | Managed PostgreSQL |
| Background work | Database outbox | Message broker when measured need |
| Cache | None | Redis if needed |
| Evidence | None | S3-compatible storage |
| Media | None | Established media server |

No Kubernetes, Kafka or custom media server.

Environments: development, staging and pilot/production. Real student data never enters development.

**Observability:** structured logs, health checks, counts of active and stale sittings, save latency, oldest unsynced item, camera failures and disk space. Logs never contain answers, codes or images.

**Capacity (Later):** load test login bursts, saves, reconnect storms, dashboard connections and database load separately before claiming 1,000.

## 22. Repository

Create directories only when they hold working code.

```text
apex/                     (C:\HOME\apex)
├── apps/
│   ├── candidate-web/
│   └── invigilator-dashboard/
├── backend/
│   ├── cmd/edge/
│   ├── cmd/central/
│   └── internal/{sittings,answers,events,...}/
├── services/vision/
├── contracts/
├── docs/{architecture,decisions,privacy,testing}/
└── README.md
```

## 23. Build order

**Current scope (Decided):** contracts for answer operations, receipts, the event envelope and epochs, tested in Go and TypeScript; the durability core with a harness for automated failure tests; an early check in real SEB over HTTPS (journal and client token survival after restart or power cut, Config Key verification, camera permission); and the edge-to-central outbox against a stub central. **Stop and report after this.** No pilot features yet. Frame contracts and the Python camera prototype come later.

**Wave 1 pre-gate security hardening status (2026-12-29, synthetic scope):** the user-authorized Wave 1 slice (`S-01`–`S-08` in `docs/engineering-plan.md`) is implemented and passes automated Go/TypeScript release gates on loopback/synthetic fixtures: hashed per-device `device_credential` offline auth and `X-Device-Credential` transport, event tenant/session binding, fail-closed non-dev startup (TLS, SEB Config Key, named staff accounts) before DB creation, per-device HMAC-signed HTTPS edge→central sync with device revocation, named invigilator/operator roles with `staff_audit` surviving purge, `transfer-response` `staff_id`/`reason` parity without credential leakage (even in central quarantine), and log/error redaction plus authenticated, audited `/inspect`. **This does not close step 2a or step 4 above:** real SEB over trusted HTTPS on Mnara/target Windows laptops and physical Q1 power-loss trials remain **unexecuted / pending**, Path A still holds, and all 10 privacy items and all 12 Mnara §27 survey items remain **OPEN**.

| Step | Deliverable | Exit condition |
|---|---|---|
| 1 | Contracts for answers, events and frames | Reviewed, with examples and tests |
| 2a | Durability prototype: one edge, two SEB computers, ten questions | Save, pull plug, resume, restart edge all pass |
| 2b | Camera prototype (parallel) | Module criteria in 13.2 pass |
| 3 | Thin slice: camera state to Go to plain list | Alert within 10 seconds |
| 4 | SEB camera, storage and HTTPS tests on Mnara hardware | Documented pass or a runtime change |
| 5 | Pilot features: authoring, sittings, dashboard, results | Release gates pass in the test lab |
| 6 | Dry run, one sitting, full cohort | Each stage reviewed |
| 7 | Evidence, investigation, home mode | Separate designs |

If SEB cannot meet the requirements, change the runtime. Do not weaken the gates.

## 24. Pilot 1

**Primary objective:** prove examination reliability and recovery.

### 24.1 Release gates

| # | Test | Pass condition |
|---|---|---|
| G1 | Internet off for 10 minutes | Work continues; all answers reach central afterward |
| G2 | One computer off the LAN for 60 seconds | Shows Not saved yet; syncs without loss |
| G3 | Pull power during scripted typing; resume on same and replacement computers | Every entry typed more than 5 seconds before the cut is present |
| G4 | Whole lab reconnects at once | No manual repair, duplicates or corruption |
| G5 | Submit while edge is unreachable | Shows Not yet received; queues and sends on reconnect |
| G6 | Unplug camera | Alert within 10 seconds; exam continues |
| G7 | Retry and replay requests | No duplicates |
| G8 | Edge server unavailable | No false Saved or Submitted |
| G9 | Restart edge service mid-exam | No acknowledged answer lost |
| G10 | Old computer returns after transfer | Its writes are rejected and kept for inspection |
| G11 | Result transfer | Export reaches stub staging receiver; production transfer refused. Does not prove Mnara integration |
| G12 | Monitoring service disabled | Answering and submitting still work |

Repeat G3 and G9 many times (**Proposed: 20 each**). One success does not establish reliability.

### 24.2 Stages

1. **Dry run:** about five volunteers, with consent; inject every failure.
2. **One sitting:** 20 to 30 students, limited by working computers. All gates already passed.
3. **Full cohort:** rotating sittings of Year 10 and 11.

### 24.3 Operations

- Printed copies of the mock in the room.
- A named person who can stop the session and switch to paper.
- A readiness check the day before and again before entry.
- After each sitting, compare submissions with attendance and record every incident.

**Stop the pilot stage** if any acknowledged answer is lost, a false confirmation appears, student data is exposed, or a result reaches production.

## 25. Decision records

| ADR | Decision | Status |
|---|---|---|
| 001 | Modular monolith, shared central and edge code | Decided for monolith; sharing proposed |
| 002 | Go, TypeScript, Python | Decided |
| 003 | Official SEB first | Decided, pending tests |
| 004 | Lab edge server delivers the exam | Proposed |
| 005 | Full-value answer operations; new epoch only on transfer | Decided |
| 006 | Camera health monitored in page, inside SEB | Decided |
| 007 | No images or recording in pilot 1 | Proposed |
| 008 | Mock results by export and stub receiver; never to production | Decided |
| 009 | Humans make misconduct decisions | Decided |
| 010 | Media server, inference location, desktop client, data residency | Open |

Each record states context, alternatives, consequences and when to revisit.

## 26. Risks

| Risk | Response |
|---|---|
| SEB cannot use the camera or keep the journal | Test in step 4, before building features |
| Lab has no webcams or too few | Survey early; budget or run camera tests on a subset |
| No backup power | Obtain it for edge and switch before the pilot |
| Certificate setup fails | Include in the first prototype |
| Scope grows before reliability is proven | Gates block new features |
| One developer or operator holds all knowledge | Runbooks and a second trained person |
| Families decline camera use | Exception path already designed |

## 27. Open questions for Mnara

- [ ] Year 10 and Year 11 enrolment
- [ ] Working lab computers, and how many have working webcams
- [ ] Operating system and version on each
- [ ] Wired or Wi-Fi
- [ ] Backup power and runtime, including the network switch
- [ ] A spare machine for the edge server
- [ ] Permission to install SEB and a certificate
- [ ] Who invigilates and who can approve exceptions
- [ ] Subjects and question types for the mock
- [ ] Available staging system and integration method
- [ ] Country, data protection contact and consent process
- [ ] Devices students have at home

## References

- [SEB Config Key](https://www.safeexambrowser.org/developer/seb-config-key.html)
- [SEB integration](https://safeexambrowser.org/developer/seb-integration.html)
- [SEB Windows user manual](https://safeexambrowser.org/windows/win_usermanual_en.html)
- [SEB configuration setting keys](https://safeexambrowser.org/developer/documents/SEB-Specification-ConfigKeys.pdf)
- [SEB platform support summary (Classtime)](https://help.classtime.com/en/articles/38110-what-is-safe-exam-browser)
- [Camera access requirements (MDN)](https://developer.mozilla.org/en-US/docs/Web/API/MediaDevices/getUserMedia)
- [Kenya Data Protection Act](https://new.kenyalaw.org/akn/ke/act/2019/24)
- [ODPC guidance on children's data](https://www.odpc.go.ke/wp-content/uploads/2025/11/ODPC-%E2%80%93-Guidance-Note-for-Processing-Childrens-Data.pdf)
