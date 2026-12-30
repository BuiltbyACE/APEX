import { describe, expect, it } from 'vitest';
import { loadValidator, utcNow } from '../src/contracts.js';
import { DurableJournal, type DurableStorage } from '../src/journal.js';
import { EdgeClient } from '../src/client.js';
import { checkCameraPermission } from '../src/seb-check.js';

const SITTING = '11111111-1111-4111-8111-111111111111';
const TOKEN = '44444444-4444-4444-8444-444444444444';
const Q1 = 'aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaa1';
const Q2 = 'aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaa2';

class MemoryStorage implements DurableStorage {
  constructor(public data = new Map<string, string>()) {}
  getItem(key: string): string | null { return this.data.get(key) ?? null; }
  setItem(key: string, value: string): void { this.data.set(key, value); }
}

function serverState(highest: number, epoch = 1, answers: Record<string, string> = {}) {
  return {
    sitting_id: SITTING, state: 'ACTIVE', active_epoch: epoch, ack_seq: highest,
    highest_committed_seq: highest, answers, receipt: null, server_time: utcNow(),
  };
}

function ack(ackSeq: number, status: 'ACCEPTED' | 'TRANSFER_REQUIRED' | 'PARTIAL_CONFLICT' = 'ACCEPTED', conflicts: unknown[] = []) {
  return {
    sitting_id: SITTING, epoch: 1, ack_seq: ackSeq, highest_committed_seq: ackSeq,
    status, conflicts: conflicts as never[], server_time: utcNow(),
  };
}

describe('durable candidate journal', () => {
  it('survives a power cut with client token, operations and next seq intact', () => {
    const disk = new MemoryStorage();
    const j = new DurableJournal(disk, SITTING, utcNow);
    j.adoptAuthentication({
      sitting_id: SITTING, exam_session_id: '33333333-3333-4333-8333-333333333333',
      device_credential: TOKEN, epoch: 1, highest_committed_seq: 0, state: 'ACTIVE',
    });
    j.recordAnswer(Q1, 'first full value');
    j.applyAck(ack(1));
    j.recordAnswer(Q2, 'second full value');
    expect(j.saveState).toBe('NOT_SAVED_YET');

    // Power cut: recreate from storage only.
    const restarted = new DurableJournal(disk, SITTING, utcNow);
    expect(restarted.clientToken).toBe(TOKEN);
    expect(restarted.ackSeq).toBe(1);
    expect(restarted.operations.map((o) => o.seq)).toEqual([1, 2]);
    expect(restarted.pendingOperations().map((o) => o.seq)).toEqual([2]);
    const batch = restarted.buildAnswerBatch('55555555-5555-4555-8555-555555555555')!;
    expect(batch.operations[0].value).toBe('second full value');
    expect(batch.epoch).toBe(1);
    restarted.applyAck(ack(2));
    expect(restarted.saveState).toBe('SAVED');
  });

  it('resumes from server highest committed seq and never reuses seq across epoch bumps', () => {
    const disk = new MemoryStorage();
    const j = new DurableJournal(disk, SITTING, utcNow);
    j.adoptAuthentication({
      sitting_id: SITTING, exam_session_id: '33333333-3333-4333-8333-333333333333',
      device_credential: TOKEN, epoch: 1, highest_committed_seq: 0, state: 'ACTIVE',
    });
    j.recordAnswer(Q1, 'old-client-1');
    j.recordAnswer(Q2, 'old-client-2');
    const replay = j.resume(serverState(1, 2));
    expect(replay.map((o) => o.seq)).toEqual([2]);
    const next = j.recordAnswer(Q1, 'from-replacement');
    expect(next.seq).toBe(3);
    expect(next.epoch).toBe(2);
  });

  it('requires transfer when client token is lost', () => {
    const disk = new MemoryStorage();
    const j = new DurableJournal(disk, SITTING, utcNow);
    expect(j.hasClientToken).toBe(false);
    j.applyAck(ack(0, 'TRANSFER_REQUIRED'));
    expect(j.saveState).toBe('TRANSFER_REQUIRED');
  });

  it('never shows Saved when the edge is unreachable', async () => {
    const disk = new MemoryStorage();
    const j = new DurableJournal(disk, SITTING, utcNow);
    j.adoptAuthentication({
      sitting_id: SITTING, exam_session_id: '33333333-3333-4333-8333-333333333333',
      device_credential: TOKEN, epoch: 1, highest_committed_seq: 0, state: 'ACTIVE',
    });
    j.recordAnswer(Q1, 'typed during outage');
    const v = loadValidator();
    const offlineFetch = (async () => { throw new Error('network down'); }) as unknown as typeof fetch;
    const client = new EdgeClient({ baseURL: 'https://edge.invalid', validator: v, fetchImpl: offlineFetch });
    const batch = j.buildAnswerBatch('55555555-5555-4555-8555-555555555555')!;
    await expect(client.sendAnswers(SITTING, batch)).rejects.toThrow('network down');
    j.markSendFailed();
    expect(j.saveState).toBe('NOT_YET_RECEIVED');
    expect(j.operations[0].value).toBe('typed during outage');
  });
});

describe('SEB early camera check', () => {
  it('stops the stream immediately and saves no frames', async () => {
    let stopped = 0;
    const media = {
      getUserMedia: async () => ({ getTracks: () => [{ stop: () => { stopped++; } }] }),
    };
    expect(await checkCameraPermission(media, true)).toEqual({ ok: true, reason: 'granted' });
    expect(stopped).toBe(1);
  });

  it('fails closed outside a secure context', async () => {
    const media = { getUserMedia: async () => { throw new Error('should not be called'); } };
    expect(await checkCameraPermission(media, false)).toEqual({ ok: false, reason: 'insecure_context' });
  });
});
