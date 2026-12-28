/**
 * SEB survival probe: single source of truth for seb-check.html and Vitest.
 *
 * Writes the same known journal snapshot (client token + two operations) to
 * both localStorage and IndexedDB with durability: 'strict', and reports
 * exactly what survived plus the delay between write completion and inspection.
 * No imports or dependencies: runs directly as a browser ES module.
 */

export const PROBE_DB_NAME = 'apex-seb-survival-v1';
export const PROBE_STORE = 'journal';
export const PROBE_DB_VERSION = 1;
export const PROBE_SITTING_ID = '00000000-0000-4000-8000-000000000001';
export const PROBE_CLIENT_TOKEN = '44444444-4444-4444-8444-444444444444';
export const PROBE_Q1 = 'aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaa1';
export const PROBE_Q2 = 'aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaa2';
export const PROBE_STORAGE_KEY = 'apex.journal.v1.' + PROBE_SITTING_ID;

export function makeProbeSnapshot() {
  const now = new Date().toISOString();
  return {
    sitting_id: PROBE_SITTING_ID,
    client_token: PROBE_CLIENT_TOKEN,
    epoch: 1,
    ack_seq: 1,
    operations: [
      { sitting_id: PROBE_SITTING_ID, epoch: 1, seq: 1, question_id: PROBE_Q1, value: 'SEB-SURVIVAL-Q1', client_time: now },
      { sitting_id: PROBE_SITTING_ID, epoch: 1, seq: 2, question_id: PROBE_Q2, value: 'SEB-SURVIVAL-Q2', client_time: now },
    ],
  };
}

/** localStorage.setItem is synchronous, but the browser may flush to disk later. */
export function writeLocalProbe(storage, key, snapshot, clock = () => Date.now()) {
  const written_at = new Date().toISOString();
  const start = clock();
  storage.setItem(key, JSON.stringify({ ...snapshot, probe_written_at: written_at }));
  return {
    backend: 'localStorage',
    storage_key: key,
    written_at,
    write_duration_ms: clock() - start,
    durability: null,
  };
}

function openProbeDB(factory) {
  return new Promise((resolve, reject) => {
    const req = factory.open(PROBE_DB_NAME, PROBE_DB_VERSION);
    req.onerror = () => reject(req.error ?? new Error('IndexedDB open failed'));
    // Schema creation must happen inside a versionchange transaction; calling
    // createObjectStore in onsuccess throws InvalidStateError in real browsers.
    req.onupgradeneeded = () => {
      const db = req.result;
      if (!db.objectStoreNames.contains(PROBE_STORE)) db.createObjectStore(PROBE_STORE);
    };
    req.onsuccess = () => resolve(req.result);
  });
}

/**
 * IndexedDB readwrite transaction with durability: 'strict'. The promise
 * resolves on transaction.complete, the point where the browser considers the
 * transaction committed to persistent storage. 'strict' is a hint per
 * IndexedDB 3.0; it is not a fsync guarantee exposed to JavaScript.
 */
export async function writeIndexedDBStrictProbe(factory, key, snapshot, clock = () => Date.now()) {
  const db = await openProbeDB(factory);
  const written_at = new Date().toISOString();
  const start = clock();
  try {
    return await new Promise((resolve, reject) => {
      let tx;
      try {
        tx = db.transaction(PROBE_STORE, 'readwrite', { durability: 'strict' });
      } catch {
        tx = db.transaction(PROBE_STORE, 'readwrite');
      }
      const durability = tx.durability ?? null;
      tx.onerror = () => reject(new Error('IndexedDB transaction failed'));
      tx.onabort = () => reject(new Error('IndexedDB transaction aborted'));
      tx.oncomplete = () => {
        resolve({
          backend: 'indexedDB-strict',
          storage_key: key,
          written_at,
          write_duration_ms: clock() - start,
          durability,
        });
      };
      const putReq = tx.objectStore(PROBE_STORE).put({ ...snapshot, probe_written_at: written_at }, key);
      putReq.onerror = () => reject(putReq.error ?? new Error('IndexedDB put failed'));
    });
  } finally {
    db.close();
  }
}

export function summarizeProbe(raw, backend, key, inspectedAt, recordedDelaySeconds, durability = null) {
  const written_at = raw ? extractWrittenAt(raw) : null;
  const approx = written_at ? Math.max(0, Date.parse(inspectedAt) - Date.parse(written_at)) : null;
  const recorded = parseDelaySeconds(recordedDelaySeconds);
  const base = {
    backend,
    storage_key: key,
    status: raw === null ? 'NOTHING_SURVIVED' : 'UNREADABLE',
    client_token: null,
    epoch: null,
    ack_seq: null,
    operations: [],
    next_seq: 1,
    pending_seqs: [],
    written_at,
    inspected_at: inspectedAt,
    /** Upper bound on write-to-interruption delay (includes time to click Inspect). */
    approx_write_to_inspection_ms: approx,
    /** Operator-supplied delay between Write and interruption, in milliseconds. */
    recorded_delay_ms: recorded,
    durability,
  };
  if (!raw) return base;
  try {
    const snap = JSON.parse(raw);
    const ops = Array.isArray(snap.operations) ? snap.operations : [];
    const next_seq = ops.reduce((m, o) => Math.max(m, Number(o.seq) || 0), 0) + 1;
    const ack_seq = typeof snap.ack_seq === 'number' ? snap.ack_seq : null;
    return {
      ...base,
      status: 'SURVIVED',
      client_token: snap.client_token ?? null,
      epoch: typeof snap.epoch === 'number' ? snap.epoch : null,
      ack_seq,
      operations: ops.map((o) => `${o.seq}:${o.question_id}=${o.value}`),
      next_seq,
      pending_seqs: ack_seq === null ? [] : ops.filter((o) => o.seq > ack_seq).map((o) => o.seq),
    };
  } catch {
    return base;
  }
}

export function readLocalProbe(storage, key, inspectedAt = new Date().toISOString(), recordedDelaySeconds) {
  return summarizeProbe(storage.getItem(key), 'localStorage', key, inspectedAt, recordedDelaySeconds);
}

export async function readIndexedDBStrictProbe(factory, key, inspectedAt = new Date().toISOString(), recordedDelaySeconds) {
  const db = await openProbeDB(factory);
  try {
    const raw = await new Promise((resolve, reject) => {
      const tx = db.transaction(PROBE_STORE, 'readonly');
      const req = tx.objectStore(PROBE_STORE).get(key);
      req.onerror = () => reject(new Error('IndexedDB get failed'));
      req.onsuccess = () => resolve(req.result ? JSON.stringify(req.result) : null);
    });
    return summarizeProbe(raw, 'indexedDB-strict', key, inspectedAt, recordedDelaySeconds, 'strict');
  } finally {
    db.close();
  }
}

function extractWrittenAt(raw) {
  try {
    const obj = JSON.parse(raw);
    return typeof obj.probe_written_at === 'string' ? obj.probe_written_at : null;
  } catch {
    return null;
  }
}

export function parseDelaySeconds(value) {
  if (!value || !value.trim()) return null;
  const n = Number(value);
  return Number.isFinite(n) && n >= 0 ? Math.round(n * 1000) : null;
}
