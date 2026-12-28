# Consent process — starting package (DRAFT)

**Status: DRAFT — not sent, not legally approved.** This starts the process for checklist items 1, 2, 4, 5, 6, 8 and 9 in `docs/privacy/checklist.md`. It contains **no student data** and is not permission to begin a dry run with student volunteers. School, Mnara and legal/DPO sign-off is required before any text is issued to families or used in a pilot.

## 1. What Pilot 1 will and will not do (plain-language baseline)

Use this wording consistently in the parent notice, child notice and staff briefing:

- The pilot is a **non-graded mock assessment** in a supervised school computer laboratory. Mock results are isolated from production report cards.
- Candidates answer on a supervised lab computer using the school-approved locked-down configuration (Safe Exam Browser only if installation and trusted CA permission are granted; that permission is OPEN). Answers are saved locally and on the school's local edge server, then synchronized to the central platform when connectivity returns.
- **No candidate images are saved or transmitted** in Pilot 1. There is no continuous audio or video recording.
- A camera permission check may be run on the early-check page; it opens the camera only to verify permission and immediately stops the stream without capturing frames. Camera availability, webcam counts and the no-camera arrangement remain OPEN until confirmed by the school.
- A technical failure (camera disconnect, network outage, device failure) is recorded as a technical event. It is **not** treated as misconduct and never blocks a candidate from answering or submitting.
- Humans make all integrity decisions; automated signals do not declare misconduct.

## 2. Parent / guardian consent notice (draft)

> **Consent for APEX mock examination (Pilot 1)**
>
> [School name] plans to run a non-graded mock examination using APEX, an examination delivery and integrity platform developed by SafariStack Solutions in partnership with Mnara. This notice explains what data is handled so you can decide whether to allow your child to take part.
>
> **What is collected:** candidate answers and answer-save receipts; examination session and device technical events (for example network interruptions or an application crash); and staff actions such as approving a transfer to a replacement computer. **No photographs, video recordings or audio recordings are saved or transmitted in this pilot.**
>
> **Why:** to deliver the mock examination reliably, recover answers after an interruption, and let invigilators resolve technical problems fairly.
>
> **Who sees it:** named school invigilators/operators, the school's data protection contact, and the technical operators maintaining the platform. Access is role-controlled. Data is not sold or used for advertising.
>
> **Choice and no-camera option:** participation is voluntary. If you decline camera use, your child will be offered an equivalent way to take the examination without camera monitoring; a technical failure or declining camera use will not be counted against the candidate. [School to confirm the exact equivalent arrangement before issuing this notice.]
>
> **How long data is kept and how to ask for access or deletion:** [School / DPO to insert the retention schedule and the named contact for access, correction and deletion requests.]
>
> **Who to contact with questions or a concern:** [School / DPO name, email, phone; incident escalation contact.]
>
> [ ] I consent to my child participating in the non-graded APEX mock examination under the terms above.
> [ ] I decline camera use and request the no-camera option (if available).
>
> Parent/guardian name: __________  Signature: __________  Date: __________

## 3. Age-appropriate child notice / assent (draft)

> **Your mock exam (APEX)**
>
> You will take a practice exam on a school computer. Your answers are saved so that if the computer or internet stops working, you can carry on without losing your work. The school can see when a computer has a technical problem so they can help you.
>
> We do **not** save pictures, video or sound of you in this practice exam. If something goes wrong with a computer or the camera, that is a technical problem, not your fault, and it will not be counted against you. A grown-up always decides about any exam-integrity question.
>
> You can ask your teacher or [named contact] if you do not want to take part or if you have a question.
>
> [ ] I understand this and I want to take part.   Name: __________  Date: __________

## 4. Process steps and owners

| Step | Owner | Status |
|---|---|---|
| 1. Confirm applicable law and guidance (Kenya / Kenya Data Protection Act 2019 confirmed via Mnara's published privacy policy; ODPC children's data guidance and named DPO/data protection contact still OPEN) | Legal / Mnara contact | OPEN — country and Act confirmed; legal assessment + DPO pending |
| 2. Complete DPIA / children's data impact assessment, covering technical events, camera permission check and future monitoring risks | Legal + technical lead | OPEN |
| 3. Define controller / processor roles for school, Mnara and SafariStack Solutions in a data processing agreement | Legal / school | OPEN |
| 4. Review and approve the parent notice and child assent above; decide consent capture method (paper vs digital) and age thresholds | School + legal | OPEN — draft ready above |
| 5. Confirm the no-camera option and equivalent exam access for families who decline | School | OPEN |
| 6. Set retention schedule and deletion procedure for operations, events, receipts, quarantine, exports and camera signals | Legal + operations | OPEN |
| 7. Complete access control / role matrix (who can read answers, events, quarantine, exports) | Technical lead + school | OPEN (stubs only today) |
| 8. Publish access, correction and deletion request process with named contact | School / DPO | OPEN |
| 9. Publish incident contact, escalation path and breach notification procedure | School / DPO | OPEN |
| 10. Sign off that Pilot 1 saves no images/recording (ADR 007) and monitoring never makes misconduct decisions (ADR 009) | Technical lead + invigilators | OPEN |

Reviewer questions and blank sign-off fields for all 10 checklist rows are in `docs/privacy/review-pack.md`.

**Hard stop:** do not load names, rosters, student images or real exam content, and do not run the dry run with student volunteers, until every row in `docs/privacy/checklist.md` is closed and signed off.
