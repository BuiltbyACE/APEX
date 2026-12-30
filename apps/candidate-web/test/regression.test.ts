import { createHash } from 'node:crypto';
import { createServer, type Server } from 'node:http';
import type { AddressInfo } from 'node:net';
import { afterEach, describe, expect, it } from 'vitest';
import { EdgeClient } from '../src/client.js';
import { loadValidator, utcNow, type Receipt, type SittingSyncState } from '../src/contracts.js';
import { DurableJournal, type DurableStorage } from '../src/journal.js';

const SITTING = '11111111-1111-4111-8111-111111111111';
const SESSION = '33333333-3333-4333-8333-333333333333';
const TOKEN = '44444444-4444-4444-8444-444444444444';
const Q1 = 'aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaa1';
const Q2 = 'aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaa2';

class MemoryStorage implements DurableStorage {
  constructor(public data = new Map<string, string>()) {}
  getItem(key: string): string | null { return this.data.get(key) ?? null; }
  setItem(key: string, value: string): void { this.data.set(key, value); }
}

function ack(ackSeq: number, status: 'ACCEPTED' | 'TRANSFER_REQUIRED' | 'PARTIAL_CONFLICT' = 'ACCEPTED', conflicts: unknown[] = []) {
  return {
    sitting_id: SITTING, epoch: 1, ack_seq: ackSeq, highest_committed_seq: ackSeq,
    status, conflicts: conflicts as never[], server_time: utcNow(),
  };
}

function receiptFor(submissionId: string, finalSeq = 1): Receipt {
  return {
    submission_id: submissionId, sitting_id: SITTING, epoch: 1, final_seq: finalSeq,
    answer_hash: 'c02ebcf17b6ffdb4a9ed65191643c9b25fd4feedd18b73dd6baa018fea2e22fa',
    submitted_at: utcNow(), status: 'SUBMITTED',
  };
}

describe('journal submission and resume durability regressions', () => {
  it('persists submitted flag, receipt and stable submission_id across restarts', () => {
    const v = loadValidator();
    const disk = new MemoryStorage();
    const j = new DurableJournal(disk, SITTING, utcNow);
    j.adoptAuthentication({
      sitting_id: SITTING, exam_session_id: SESSION, device_credential: TOKEN,
      epoch: 1, highest_committed_seq: 0, state: 'ACTIVE',
    });
    expect(j.buildSubmitRequest()).not.toBeNull();

    // Fresh journal that never authenticated cannot build a valid submit request.
    const unauthed = new DurableJournal(new MemoryStorage(), SITTING, utcNow);
    expect(unauthed.buildSubmitRequest()).toBeNull();

    j.recordAnswer(Q1, 'full answer 1');
    j.applyAck(ack(1));
    const req1 = j.buildSubmitRequest()!;
    v.assert('submit-request', req1);
    expect(req1.final_seq).toBe(1);
    expect(j.buildSubmitRequest()!.submission_id).toBe(req1.submission_id);

    // Retry after reload before confirmation keeps the same submission_id.
    const reloaded = new DurableJournal(disk, SITTING, utcNow);
    expect(reloaded.buildSubmitRequest()!.submission_id).toBe(req1.submission_id);

    const r = receiptFor(req1.submission_id, 1);
    v.assert('receipt', r);
    reloaded.markSubmitted(r);

    const afterConfirm = new DurableJournal(disk, SITTING, utcNow);
    expect(afterConfirm.isSubmitted).toBe(true);
    expect(afterConfirm.submissionReceipt).toEqual(r);
  });

  it('resume adopts a server receipt (e.g. deadline Finalize) and never replays into a submitted sitting', () => {
    const disk = new MemoryStorage();
    const j = new DurableJournal(disk, SITTING, utcNow);
    j.adoptAuthentication({
      sitting_id: SITTING, exam_session_id: SESSION, device_credential: TOKEN,
      epoch: 1, highest_committed_seq: 0, state: 'ACTIVE',
    });
    j.recordAnswer(Q1, 'before deadline');
    j.applyAck(ack(1));
    j.recordAnswer(Q2, 'typed just before finalize');

    const r = receiptFor('77777777-7777-4777-8777-777777777777', 1);
    const serverState: SittingSyncState = {
      sitting_id: SITTING, state: 'TIME_EXPIRED', active_epoch: 1, ack_seq: 1,
      highest_committed_seq: 1, answers: { [Q1]: 'before deadline' }, receipt: r,
      server_time: utcNow(),
    };
    const replay = j.resume(serverState);
    expect(replay).toEqual([]);
    expect(j.isSubmitted).toBe(true);
    expect(j.submissionReceipt).toEqual(r);

    const reloaded = new DurableJournal(disk, SITTING, utcNow);
    expect(reloaded.isSubmitted).toBe(true);
    expect(reloaded.submissionReceipt).toEqual(r);
  });

  it('reflects SAVED after reload or resume when nothing is pending and not submitted', () => {
    const disk = new MemoryStorage();
    const j = new DurableJournal(disk, SITTING, utcNow);
    j.adoptAuthentication({
      sitting_id: SITTING, exam_session_id: SESSION, device_credential: TOKEN,
      epoch: 1, highest_committed_seq: 0, state: 'ACTIVE',
    });
    j.recordAnswer(Q1, 'saved');
    j.applyAck(ack(1));
    expect(new DurableJournal(disk, SITTING, utcNow).saveState).toBe('SAVED');

    j.recordAnswer(Q2, 'pending');
    const serverState: SittingSyncState = {
      sitting_id: SITTING, state: 'ACTIVE', active_epoch: 1, ack_seq: 2,
      highest_committed_seq: 2, answers: {}, receipt: null, server_time: utcNow(),
    };
    j.resume(serverState);
    expect(j.saveState).toBe('SAVED');
  });

  it('zero sequence cursors validate in shared schemas', () => {
    const v = loadValidator();
    expect(v.validate('answer-ack', {
      ...ack(0), status: 'ACCEPTED',
    })).toBe(true);
    expect(v.validate('sitting-sync-state', {
      sitting_id: SITTING, state: 'ACTIVE', active_epoch: 1, ack_seq: 0,
      highest_committed_seq: 0, answers: {}, receipt: null, server_time: utcNow(),
    })).toBe(true);
    expect(v.validate('receipt', receiptFor('77777777-7777-4777-8777-777777777777', 0))).toBe(true);
    expect(v.validate('submit-request', {
      submission_id: '77777777-7777-4777-8777-777777777777', sitting_id: SITTING,
      epoch: 1, client_token: TOKEN, final_seq: 0, client_time: utcNow(),
    })).toBe(true);
    // Operation seq itself still starts at 1.
    expect(v.validate('answer-operation', {
      sitting_id: SITTING, epoch: 1, seq: 0, question_id: Q1, value: 'x', client_time: utcNow(),
    })).toBe(false);
  });
});

describe('EdgeClient against Config-Key-enforced edge', () => {
  let server: Server | null = null;
  afterEach(async () => {
    if (server) {
      const s = server;
      server = null;
      await new Promise<void>((resolve) => s.close(() => resolve()));
    }
  });

  it('sends X-SafeExamBrowser-ConfigKeyHash for the exact request URL and accepts zero-seq acks', async () => {
    const configKey = 'edge-pinned-config-key-for-client-test';
    const v = loadValidator();
    let sawLegacyHeader = false;
    let lastURLForHash = '';
    const seenDeviceCredentials: Record<string, string | undefined> = {};

    server = createServer((req, res) => {
      const chunks: Buffer[] = [];
      req.on('data', (c: Buffer) => chunks.push(c));
      req.on('end', () => {
        const body = Buffer.concat(chunks).toString('utf8');
        if (req.headers['x-seb-config-key']) sawLegacyHeader = true;
        seenDeviceCredentials[req.url ?? ''] = req.headers['x-device-credential'] as string | undefined;
        const reqURL = `http://${req.headers.host}${req.url}`;
        lastURLForHash = reqURL;
        const expected = createHash('sha256').update(reqURL + configKey, 'utf8').digest('hex');
        if (req.headers['x-safeexambrowser-configkeyhash'] !== expected) {
          res.writeHead(403, { 'Content-Type': 'application/json' });
          res.end(JSON.stringify({ code: 'FORBIDDEN', message: 'SEB Config Key verification failed' }));
          return;
        }

        res.writeHead(200, { 'Content-Type': 'application/json' });
        if (req.method === 'GET' && req.url?.startsWith('/api/v1/sittings/')) {
          res.end(JSON.stringify({
            sitting_id: SITTING, state: 'ACTIVE', active_epoch: 1, ack_seq: 0,
            highest_committed_seq: 0, answers: {}, receipt: null, server_time: utcNow(),
          }));
          return;
        }
        if (req.url?.endsWith('/answers')) {
          res.end(JSON.stringify({
            sitting_id: SITTING, epoch: 1, ack_seq: 0, highest_committed_seq: 1,
            status: 'PARTIAL_CONFLICT',
            conflicts: [{ sitting_id: SITTING, epoch: 1, seq: 1, reason: 'stale_client' }],
            server_time: utcNow(),
          }));
          return;
        }
        if (req.url?.endsWith('/submit')) {
          res.end(JSON.stringify(receiptFor('77777777-7777-4777-8777-777777777777', 0)));
          return;
        }
        if (req.url?.endsWith('/authenticate')) {
          res.end(JSON.stringify({
            sitting_id: SITTING, exam_session_id: SESSION, device_credential: TOKEN,
            epoch: 1, highest_committed_seq: 0, state: 'ACTIVE',
          }));
          return;
        }
        res.end(JSON.stringify({ ok: true, received: body.length }));
      });
    });
    await new Promise<void>((resolve) => server!.listen(0, '127.0.0.1', () => resolve()));
    const baseURL = `http://127.0.0.1:${(server.address() as AddressInfo).port}`;

    const client = new EdgeClient({ baseURL, configKey, validator: v });
    const auth = await client.authenticate('CODE-123');
    expect(auth.device_credential).toBe(TOKEN);

    const st = await client.syncState(SITTING, auth.device_credential);
    expect(st.ack_seq).toBe(0);
    expect(seenDeviceCredentials[`/api/v1/sittings/${SITTING}`]).toBe(TOKEN);

    const batch = {
      batch_id: '55555555-5555-4555-8555-555555555555', sitting_id: SITTING, epoch: 1, client_token: TOKEN,
      operations: [{ sitting_id: SITTING, epoch: 1, seq: 1, question_id: Q1, value: 'x', client_time: utcNow() }],
    };
    const a = await client.sendAnswers(SITTING, batch);
    expect(a.ack_seq).toBe(0);
    expect(a.status).toBe('PARTIAL_CONFLICT');
    expect(seenDeviceCredentials[`/api/v1/sittings/${SITTING}/answers`]).toBe(TOKEN);

    const r = await client.submit(SITTING, {
      submission_id: '77777777-7777-4777-8777-777777777777', sitting_id: SITTING,
      epoch: 1, client_token: TOKEN, final_seq: 0, client_time: utcNow(),
    });
    expect(r.final_seq).toBe(0);
    expect(seenDeviceCredentials[`/api/v1/sittings/${SITTING}/submit`]).toBe(TOKEN);
    expect(sawLegacyHeader).toBe(false);
    expect(lastURLForHash.startsWith(baseURL + '/api/v1/')).toBe(true);
  });
});
