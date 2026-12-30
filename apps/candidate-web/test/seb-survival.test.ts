import { closeSync, openSync, readFileSync, writeFileSync, writeSync, fsyncSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { spawnSync } from 'node:child_process';
import { describe, expect, it } from 'vitest';
import { utcNow } from '../src/contracts.js';
import { DurableJournal, journalStorageKey, type DurableStorage } from '../src/journal.js';

/**
 * Real file-backed DurableStorage. Every setItem is written synchronously and
 * fsync'd, so there is no in-memory write buffer that could be lost on process
 * death. This is still an OS-level simulation: it cannot reproduce a hardware
 * power cut or SEB deleting its browser profile.
 */
class FileStorage implements DurableStorage {
  constructor(private readonly file: string) {}
  getItem(key: string): string | null {
    try {
      const parsed = JSON.parse(readFileSync(this.file, 'utf8')) as Record<string, string>;
      return parsed[key] ?? null;
    } catch {
      return null;
    }
  }
  setItem(key: string, value: string): void {
    const fd = openSync(this.file, 'w');
    try {
      writeSync(fd, JSON.stringify({ [key]: value }));
      fsyncSync(fd);
    } finally {
      closeSync(fd);
    }
  }
}

const SITTING = '00000000-0000-4000-8000-000000000001';
const TOKEN = '44444444-4444-4444-8444-444444444444';
const Q1 = 'aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaa1';
const Q2 = 'aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaa2';
const BATCH_ID = '55555555-5555-4555-8555-555555555555';
const STORAGE_KEY = journalStorageKey(SITTING);

interface SurvivingData {
  storage_key: string;
  client_token: string;
  epoch: number;
  ack_seq: number;
  operations: Array<{ seq: number; question_id: string; value: string }>;
  next_seq: number;
  pending_seqs: number[];
  file_bytes: number;
}

function writeKnownEntries(file: string): void {
  const disk = new FileStorage(file);
  const j = new DurableJournal(disk, SITTING, utcNow);
  j.adoptAuthentication({
    sitting_id: SITTING, exam_session_id: '33333333-3333-4333-8333-333333333333',
    device_credential: TOKEN, epoch: 1, highest_committed_seq: 0, state: 'ACTIVE',
  });
  const op1 = j.recordAnswer(Q1, 'SEB-SURVIVAL-Q1');
  j.applyAck({
    sitting_id: SITTING, epoch: 1, ack_seq: op1.seq, highest_committed_seq: op1.seq,
    status: 'ACCEPTED', conflicts: [], server_time: utcNow(),
  });
  j.recordAnswer(Q2, 'SEB-SURVIVAL-Q2'); // unacknowledged: must survive too
}

function assertExactSurvival(data: SurvivingData): void {
  expect(data.storage_key).toBe(STORAGE_KEY);
  expect(data.client_token).toBe(TOKEN);
  expect(data.epoch).toBe(1);
  expect(data.ack_seq).toBe(1);
  expect(data.operations).toEqual([
    { seq: 1, question_id: Q1, value: 'SEB-SURVIVAL-Q1' },
    { seq: 2, question_id: Q2, value: 'SEB-SURVIVAL-Q2' },
  ]);
  expect(data.next_seq).toBe(3);
  expect(data.pending_seqs).toEqual([2]);
  expect(data.file_bytes).toBeGreaterThan(0);
}

function report(label: string, data: SurvivingData): void {
  console.log(
    `[SEB survival | ${label}] key=${data.storage_key} token=${data.client_token} ` +
    `epoch=${data.epoch} ack_seq=${data.ack_seq} next_seq=${data.next_seq} ` +
    `pending=[${data.pending_seqs.join(',')}] ` +
    `operations=${data.operations.map((o) => `${o.seq}:${o.question_id}=${o.value}`).join('; ')} ` +
    `bytes=${data.file_bytes}`,
  );
}

/** Reads the file from a brand-new OS process: the writing process is gone. */
function readFromFreshProcess(file: string): SurvivingData {
  const reader = `
    const fs = require('node:fs');
    const key = process.argv[2];
    const file = process.argv[3];
    const raw = fs.readFileSync(file, 'utf8');
    const snap = JSON.parse(JSON.parse(raw)[key]);
    const operations = snap.operations.map((o) => ({ seq: o.seq, question_id: o.question_id, value: o.value }));
    const nextSeq = operations.reduce((m, o) => Math.max(m, o.seq), 0) + 1;
    process.stdout.write(JSON.stringify({
      storage_key: key, client_token: snap.client_token, epoch: snap.epoch, ack_seq: snap.ack_seq,
      operations, next_seq: nextSeq, pending_seqs: operations.filter((o) => o.seq > snap.ack_seq).map((o) => o.seq),
      file_bytes: Buffer.byteLength(raw, 'utf8'),
    }));
  `;
  const res = spawnSync(process.execPath, ['-e', reader, 'seb-survival', STORAGE_KEY, file], { encoding: 'utf8' });
  if (res.status !== 0) throw new Error(`fresh process failed: ${res.stderr}`);
  return JSON.parse(res.stdout) as SurvivingData;
}

function makeFile(name: string): string {
  return join(tmpdir(), `apex-seb-survival-${name}-${process.pid}-${Date.now()}.json`);
}

describe('SEB check: journal and client token survival', () => {
  it('close SEB (clean quit and reopen): fresh journal reads exact token and both entries', () => {
    const file = makeFile('close');
    writeKnownEntries(file);
    // Clean quit: no in-memory state is carried over; SEB opens the same profile/origin.
    const reopened = new DurableJournal(new FileStorage(file), SITTING, utcNow);
    const data: SurvivingData = {
      storage_key: STORAGE_KEY,
      client_token: reopened.clientToken,
      epoch: reopened.epoch,
      ack_seq: reopened.ackSeq,
      operations: reopened.operations.map((o) => ({ seq: o.seq, question_id: o.question_id, value: o.value })),
      next_seq: reopened.buildAnswerBatch(BATCH_ID)!.operations.reduce((m, o) => Math.max(m, o.seq), 0) + 1,
      pending_seqs: reopened.pendingOperations().map((o) => o.seq),
      file_bytes: readFileSync(file).length,
    };
    assertExactSurvival(data);
    report('close SEB', data);
  });

  it('kill SEB process (no shutdown handler): fresh OS process reads exact token and both entries', () => {
    const file = makeFile('kill');
    writeKnownEntries(file);
    const data = readFromFreshProcess(file);
    assertExactSurvival(data);
    report('kill SEB process', data);
  });

  it('cut power (fsync only, RAM lost): fresh OS process reads exact token and both entries', () => {
    const file = makeFile('power');
    writeKnownEntries(file);
    // No graceful shutdown, no flush from memory; only the fsync'd file remains.
    const data = readFromFreshProcess(file);
    assertExactSurvival(data);
    report('cut power (simulated)', data);
  });

  it('reports exactly what is lost when the SEB browser profile/localStorage is cleared', () => {
    const file = makeFile('cleared');
    writeKnownEntries(file);
    // Simulate "Clear browser session when ending..." / "Delete cache when terminating SEB":
    // the origin's localStorage entry is deleted.
    const map = JSON.parse(readFileSync(file, 'utf8')) as Record<string, string>;
    delete map[STORAGE_KEY];
    writeFileSync(file, JSON.stringify(map));
    const j = new DurableJournal(new FileStorage(file), SITTING, utcNow);
    expect(j.hasClientToken).toBe(false);
    expect(j.operations).toEqual([]);
    expect(j.pendingOperations()).toEqual([]);
    // An unrecognized fresh token cannot prove same-client; server requires transfer.
    j.applyAck({
      sitting_id: SITTING, epoch: 1, ack_seq: 0, highest_committed_seq: 0,
      status: 'TRANSFER_REQUIRED', conflicts: [], server_time: utcNow(),
    });
    expect(j.saveState).toBe('TRANSFER_REQUIRED');
    console.log('[SEB survival | profile cleared] client_token=<missing> operations=[] next_seq=1 saveState=TRANSFER_REQUIRED');
  });
});
