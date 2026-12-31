import { describe, expect, it } from 'vitest';
import { loadValidator, utcNow, type AnswerAck, type Receipt, type SittingSyncState } from '../src/contracts.js';
import { DurableJournal, journalStorageKey, type DurableStorage } from '../src/journal.js';

const SITTING = '11111111-1111-4111-8111-111111111111';
const SESSION = '33333333-3333-4333-8333-333333333333';
const TOKEN = '44444444-4444-4444-8444-444444444444';
const BATCH = '55555555-5555-4555-8555-555555555555';
const SUBMISSION = '77777777-7777-4777-8777-777777777777';
const Q1 = 'aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaa1';
const Q2 = 'aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaa2';
const Q3 = 'aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaa3';
const HASH = 'c02ebcf17b6ffdb4a9ed65191643c9b25fd4feedd18b73dd6baa018fea2e22fa';

class MemoryStorage implements DurableStorage {
  writes = 0;
  constructor(public data = new Map<string, string>()) {}
  getItem(key: string): string | null { return this.data.get(key) ?? null; }
  setItem(key: string, value: string): void { this.writes++; this.data.set(key, value); }
}

function ack(ackSeq: number, status: AnswerAck['status'] = 'ACCEPTED', conflicts: Array<{ seq: number; reason: string }> = []): AnswerAck {
  return {
    sitting_id: SITTING, epoch: 1, ack_seq: ackSeq, highest_committed_seq: ackSeq,
    status,
    conflicts: conflicts.map((c) => ({ sitting_id: SITTING, epoch: 1, seq: c.seq, reason: c.reason })),
    server_time: utcNow(),
  };
}

function receipt(status: Receipt['status'], revision = 1): Receipt {
  const r: Receipt = {
    submission_id: SUBMISSION, sitting_id: SITTING, epoch: 1, final_seq: 2,
    answer_hash: HASH, submitted_at: '2026-12-25T06:00:01Z', status, revision,
  };
  if (!loadValidator().validate('receipt', r)) {
    throw new Error(`invalid receipt fixture: ${loadValidator().errors('receipt')}`);
  }
  return r;
}

function serverState(highest: number, r: Receipt | null, state = 'ACTIVE'): SittingSyncState {
  return {
    sitting_id: SITTING, state, active_epoch: 1, ack_seq: highest,
    highest_committed_seq: highest, answers: {}, receipt: r, server_time: utcNow(),
  };
}

function authedJournal(disk: MemoryStorage): DurableJournal {
  const j = new DurableJournal(disk, SITTING, utcNow);
  j.adoptAuthentication({
    sitting_id: SITTING, exam_session_id: SESSION, device_credential: TOKEN,
    epoch: 1, highest_committed_seq: 0, state: 'ACTIVE',
  });
  return j;
}

function storedReviewSeqs(disk: MemoryStorage): number[] {
  const raw = disk.getItem(journalStorageKey(SITTING));
  if (!raw) throw new Error('journal not persisted');
  return (JSON.parse(raw) as { review_pending_seqs?: number[] }).review_pending_seqs ?? [];
}

describe('journal review-pending sequence durability', () => {
  it('(a) persists after_deadline conflict seqs when ack_seq does not advance', () => {
    const v = loadValidator();
    const disk = new MemoryStorage();
    const j = authedJournal(disk);
    j.recordAnswer(Q1, 'first');
    j.recordAnswer(Q2, 'late');
    j.applyAck(ack(1));
    expect(j.ackSeq).toBe(1);

    const conflictAck = ack(1, 'PARTIAL_CONFLICT', [{ seq: 2, reason: 'after_deadline' }]);
    expect(v.validate('answer-ack', conflictAck)).toBe(true);
    j.applyAck(conflictAck);
    expect(j.ackSeq).toBe(1);
    expect(j.saveState).toBe('CONFLICT_PENDING_REVIEW');
    expect(storedReviewSeqs(disk)).toEqual([2]);

    const restarted = new DurableJournal(disk, SITTING, utcNow);
    expect(restarted.ackSeq).toBe(1);
    expect(restarted.saveState).toBe('CONFLICT_PENDING_REVIEW');
    expect(restarted.pendingOperations()).toEqual([]);
    expect(restarted.buildAnswerBatch(BATCH)).toBeNull();
  });

  it('(b) deduplicates and sorts repeated after_deadline seqs without redundant writes', () => {
    const disk = new MemoryStorage();
    const j = authedJournal(disk);
    j.recordAnswer(Q1, 'one');
    j.recordAnswer(Q2, 'two');
    j.recordAnswer(Q3, 'three');
    j.recordAnswer(Q1, 'four');

    j.applyAck(ack(0, 'PARTIAL_CONFLICT', [
      { seq: 3, reason: 'after_deadline' },
      { seq: 1, reason: 'after_deadline' },
      { seq: 3, reason: 'after_deadline' },
    ]));
    expect(storedReviewSeqs(disk)).toEqual([1, 3]);

    const writesAfterFirst = disk.writes;
    j.applyAck(ack(0, 'PARTIAL_CONFLICT', [
      { seq: 1, reason: 'after_deadline' },
      { seq: 3, reason: 'after_deadline' },
    ]));
    expect(storedReviewSeqs(disk)).toEqual([1, 3]);
    expect(disk.writes).toBe(writesAfterFirst);
  });

  it('(c) leaves non-after_deadline conflicts out of review seqs but still flags conflict state', () => {
    const disk = new MemoryStorage();
    const j = authedJournal(disk);
    j.recordAnswer(Q1, 'one');
    j.applyAck(ack(0, 'PARTIAL_CONFLICT', [
      { seq: 1, reason: 'content_conflict' },
      { seq: 1, reason: 'stale_epoch' },
      { seq: 1, reason: 'stale_client' },
      { seq: 1, reason: 'invalid_epoch' },
    ]));
    expect(j.saveState).toBe('CONFLICT_PENDING_REVIEW');
    expect(storedReviewSeqs(disk)).toEqual([]);

    const transferDisk = new MemoryStorage();
    const tj = authedJournal(transferDisk);
    tj.recordAnswer(Q1, 'one');
    tj.applyAck(ack(0, 'TRANSFER_REQUIRED', [{ seq: 1, reason: 'after_deadline' }]));
    expect(tj.saveState).toBe('TRANSFER_REQUIRED');
    expect(storedReviewSeqs(transferDisk)).toEqual([1]);
  });

  it('(d) excludes review seqs from pending/batch but keeps buildSubmitRequest final_seq at max local seq', () => {
    const v = loadValidator();
    const disk = new MemoryStorage();
    const j = authedJournal(disk);
    j.recordAnswer(Q1, 'one');
    j.recordAnswer(Q2, 'two');
    j.recordAnswer(Q3, 'three');

    j.applyAck(ack(0, 'PARTIAL_CONFLICT', [{ seq: 2, reason: 'after_deadline' }]));
    expect(j.pendingOperations().map((op) => op.seq)).toEqual([1, 3]);
    const batch = j.buildAnswerBatch(BATCH)!;
    expect(batch.operations.map((op) => op.seq)).toEqual([1, 3]);
    expect(v.validate('answer-batch', batch)).toBe(true);

    const req = j.buildSubmitRequest()!;
    expect(req.final_seq).toBe(3);
    expect(v.validate('submit-request', req)).toBe(true);

    j.applyAck(ack(0, 'PARTIAL_CONFLICT', [
      { seq: 1, reason: 'after_deadline' },
      { seq: 3, reason: 'after_deadline' },
    ]));
    expect(j.pendingOperations()).toEqual([]);
    expect(j.buildAnswerBatch(BATCH)).toBeNull();
    expect(j.buildSubmitRequest()!.final_seq).toBe(3);
    expect(j.saveState).toBe('CONFLICT_PENDING_REVIEW');
  });

  it('(e) markSubmitted AWAITING_REVIEW holds review state and SUBMITTED clears review seqs', () => {
    const v = loadValidator();
    const disk = new MemoryStorage();
    const j = authedJournal(disk);
    j.recordAnswer(Q1, 'one');
    j.recordAnswer(Q2, 'two');
    j.applyAck(ack(2, 'ACCEPTED'));
    j.applyAck(ack(2, 'PARTIAL_CONFLICT', [{ seq: 2, reason: 'after_deadline' }]));
    expect(j.saveState).toBe('CONFLICT_PENDING_REVIEW');

    const awaitReceipt = receipt('AWAITING_REVIEW', 2);
    expect(v.validate('receipt', awaitReceipt)).toBe(true);
    j.markSubmitted(awaitReceipt);
    expect(j.isSubmitted).toBe(true);
    expect(j.saveState).toBe('CONFLICT_PENDING_REVIEW');
    expect(storedReviewSeqs(disk)).toEqual([2]);

    // Calling markSubmitted() without an explicit receipt falls back to the stored AWAITING_REVIEW receipt.
    j.markSubmitted();
    expect(j.saveState).toBe('CONFLICT_PENDING_REVIEW');

    const reloadedAwait = new DurableJournal(disk, SITTING, utcNow);
    expect(reloadedAwait.saveState).toBe('CONFLICT_PENDING_REVIEW');

    const subReceipt = receipt('SUBMITTED', 3);
    expect(v.validate('receipt', subReceipt)).toBe(true);
    reloadedAwait.markSubmitted(subReceipt);
    expect(reloadedAwait.saveState).toBe('SAVED');
    expect(storedReviewSeqs(disk)).toEqual([]);

    const afterClear = new DurableJournal(disk, SITTING, utcNow);
    expect(afterClear.saveState).toBe('SAVED');
    expect(afterClear.submissionReceipt).toEqual(subReceipt);
  });

  it('(f) resume with AWAITING_REVIEW returns [] and holds conflict, SUBMITTED clears review seqs to SAVED', () => {
    const v = loadValidator();
    const disk = new MemoryStorage();
    const j = authedJournal(disk);
    j.recordAnswer(Q1, 'one');
    j.recordAnswer(Q2, 'two');
    j.applyAck(ack(1));
    j.applyAck(ack(1, 'PARTIAL_CONFLICT', [{ seq: 2, reason: 'after_deadline' }]));

    const awaitReceipt = receipt('AWAITING_REVIEW', 2);
    const stateAwait = serverState(1, awaitReceipt, 'SUBMITTED');
    expect(v.validate('sitting-sync-state', stateAwait)).toBe(true);
    expect(j.resume(stateAwait)).toEqual([]);
    expect(j.saveState).toBe('CONFLICT_PENDING_REVIEW');
    expect(j.isSubmitted).toBe(true);
    expect(storedReviewSeqs(disk)).toEqual([2]);

    const subReceipt = receipt('SUBMITTED', 3);
    const stateSub = serverState(2, subReceipt, 'SUBMITTED');
    expect(v.validate('sitting-sync-state', stateSub)).toBe(true);
    expect(j.resume(stateSub)).toEqual([]);
    expect(j.saveState).toBe('SAVED');
    expect(storedReviewSeqs(disk)).toEqual([]);
    expect(new DurableJournal(disk, SITTING, utcNow).saveState).toBe('SAVED');

    // A fresh device learning about an AWAITING_REVIEW receipt from the server also flags review.
    const freshDisk = new MemoryStorage();
    const fresh = authedJournal(freshDisk);
    expect(fresh.resume(serverState(2, awaitReceipt, 'SUBMITTED'))).toEqual([]);
    expect(fresh.saveState).toBe('CONFLICT_PENDING_REVIEW');
  });

  it('(g) constructor restore with non-empty review seqs never falls into empty-pending SAVED', () => {
    const disk = new MemoryStorage();
    const j = authedJournal(disk);
    j.recordAnswer(Q1, 'one');
    j.recordAnswer(Q2, 'two');
    j.applyAck(ack(2, 'ACCEPTED'));

    // Seed an unsorted, duplicated review_pending_seqs list on an already-acknowledged journal.
    const key = journalStorageKey(SITTING);
    const seeded = JSON.parse(disk.getItem(key)!) as Record<string, unknown>;
    seeded.review_pending_seqs = [2, 1, 2];
    disk.setItem(key, JSON.stringify(seeded));

    const restored = new DurableJournal(disk, SITTING, utcNow);
    expect(restored.pendingOperations()).toEqual([]);
    expect(restored.saveState).toBe('CONFLICT_PENDING_REVIEW');

    restored.resume(serverState(2, null, 'ACTIVE'));
    expect(restored.saveState).toBe('CONFLICT_PENDING_REVIEW');
    expect(storedReviewSeqs(disk)).toEqual([1, 2]);
  });
});
