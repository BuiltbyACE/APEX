import { describe, expect, it } from 'vitest';
import {
  PROBE_CLIENT_TOKEN, PROBE_DB_NAME, PROBE_Q1, PROBE_Q2, PROBE_STORAGE_KEY,
  makeProbeSnapshot, parseDelaySeconds, readIndexedDBStrictProbe, readLocalProbe,
  summarizeProbe, writeIndexedDBStrictProbe, writeLocalProbe,
  type ProbeIDBDatabase, type ProbeIDBFactory, type ProbeIDBRequest,
  type ProbeIDBTransaction, type ProbeStorage,
} from '../seb-probe.js';

class MemoryStorage implements ProbeStorage {
  private map = new Map<string, string>();
  getItem(key: string): string | null { return this.map.get(key) ?? null; }
  setItem(key: string, value: string): void { this.map.set(key, value); }
  removeItem(key: string): void { this.map.delete(key); }
}

/**
 * In-memory IndexedDB double that records transaction durability options and
 * fires oncomplete only after the put succeeds. It simulates the IDB API
 * contract; it cannot prove a real browser's disk flush (MDN: 'strict' is a hint).
 */
class FakeIDBFactory implements ProbeIDBFactory {
  readonly stores = new Map<string, Map<string, unknown>>();
  readonly durabilityRequests: Array<string | undefined> = [];
  readonly effectiveDurability: Array<string | undefined> = [];
  upgradeEvents = 0;
  closed = 0;

  private req<T>(value?: T, error?: unknown): ProbeIDBRequest<T> {
    const r: ProbeIDBRequest<T> = {
      result: value as T, error,
      onsuccess: null, onerror: null, onupgradeneeded: null,
    };
    queueMicrotask(() => {
      if (error) r.onerror?.(); else r.onsuccess?.();
    });
    return r;
  }

  private store(name: string): Map<string, unknown> {
    let s = this.stores.get(name);
    if (!s) { s = new Map(); this.stores.set(name, s); }
    return s;
  }

  open(_name: string, _version?: number): ProbeIDBRequest<ProbeIDBDatabase> {
    let inUpgrade = false;
    const db: ProbeIDBDatabase = {
      objectStoreNames: { contains: (name) => this.stores.has(name) },
      createObjectStore: (name) => {
        if (!inUpgrade) throw new Error('InvalidStateError: createObjectStore requires a versionchange transaction');
        this.store(name);
      },
      close: () => { this.closed++; },
      transaction: (storeName, mode, options) => {
        this.durabilityRequests.push(options?.durability);
        const s = this.store(storeName);
        const tx: ProbeIDBTransaction = {
          durability: options?.durability ?? 'default',
          oncomplete: null, onerror: null, onabort: null,
          objectStore: () => ({
            put: (value, key) => {
              if (mode !== 'readwrite') throw new Error('read-only transaction');
              this.effectiveDurability.push(tx.durability);
              return this.req(s.set(key, value));
            },
            get: (key) => this.req(s.get(key)),
          }),
        };
        queueMicrotask(() => tx.oncomplete?.());
        return tx;
      },
    };
    const req = this.req(db);
    if (!this.stores.has('journal')) {
      const onsuccess = req.onsuccess;
      this.upgradeEvents++;
      req.onsuccess = () => {
        inUpgrade = true;
        try { req.onupgradeneeded?.(); } finally { inUpgrade = false; }
        onsuccess?.();
      };
    }
    return req;
  }
}

const INSPECTED_AT = '2026-12-25T12:00:10.000Z';

describe('SEB survival probe: localStorage vs IndexedDB strict durability', () => {
  it('writes the same known journal snapshot to localStorage and reports exact survival and delay', () => {
    const storage = new MemoryStorage();
    const snapshot = makeProbeSnapshot();
    const w = writeLocalProbe(storage, PROBE_STORAGE_KEY, snapshot, () => 1000);
    expect(w.backend).toBe('localStorage');
    expect(w.storage_key).toBe(PROBE_STORAGE_KEY);
    expect(Number.isFinite(Date.parse(w.written_at))).toBe(true);
    expect(w.write_duration_ms).toBe(0);
    const report = readLocalProbe(storage, PROBE_STORAGE_KEY, INSPECTED_AT, '5');
    expect(report.status).toBe('SURVIVED');
    expect(report.client_token).toBe(PROBE_CLIENT_TOKEN);
    expect(report.epoch).toBe(1);
    expect(report.ack_seq).toBe(1);
    expect(report.operations).toEqual([
      `1:${PROBE_Q1}=SEB-SURVIVAL-Q1`,
      `2:${PROBE_Q2}=SEB-SURVIVAL-Q2`,
    ]);
    expect(report.next_seq).toBe(3);
    expect(report.pending_seqs).toEqual([2]);
    expect(report.approx_write_to_inspection_ms).toBe(Math.max(0, Date.parse(INSPECTED_AT) - Date.parse(w.written_at)));
    expect(report.recorded_delay_ms).toBe(5000);
  });

  it('writes with IndexedDB durability: strict and reports exact survival', async () => {
    const idb = new FakeIDBFactory();
    const w = await writeIndexedDBStrictProbe(idb, PROBE_STORAGE_KEY, makeProbeSnapshot(), () => 1000);
    expect(w.backend).toBe('indexedDB-strict');
    expect(w.durability).toBe('strict');
    expect(idb.durabilityRequests).toContain('strict');
    expect(idb.effectiveDurability).toContain('strict');
    expect(idb.upgradeEvents).toBe(1);
    expect(idb.closed).toBe(1);

    const report = await readIndexedDBStrictProbe(idb, PROBE_STORAGE_KEY, INSPECTED_AT, '2.5');
    expect(report.status).toBe('SURVIVED');
    expect(report.client_token).toBe(PROBE_CLIENT_TOKEN);
    expect(report.epoch).toBe(1);
    expect(report.ack_seq).toBe(1);
    expect(report.operations).toEqual([
      `1:${PROBE_Q1}=SEB-SURVIVAL-Q1`,
      `2:${PROBE_Q2}=SEB-SURVIVAL-Q2`,
    ]);
    expect(report.next_seq).toBe(3);
    expect(report.pending_seqs).toEqual([2]);
    expect(report.durability).toBe('strict');
    expect(report.approx_write_to_inspection_ms).toBe(Math.max(0, Date.parse(INSPECTED_AT) - Date.parse(w.written_at)));
    expect(report.recorded_delay_ms).toBe(2500);
  });

  it('reports exactly what is lost when either backend is cleared', async () => {
    const storage = new MemoryStorage();
    const idb = new FakeIDBFactory();
    writeLocalProbe(storage, PROBE_STORAGE_KEY, makeProbeSnapshot());
    await writeIndexedDBStrictProbe(idb, PROBE_STORAGE_KEY, makeProbeSnapshot());
    storage.removeItem(PROBE_STORAGE_KEY);
    idb.stores.get('journal')!.clear();

    const local = readLocalProbe(storage, PROBE_STORAGE_KEY, INSPECTED_AT);
    const indexed = await readIndexedDBStrictProbe(idb, PROBE_STORAGE_KEY, INSPECTED_AT);
    for (const report of [local, indexed]) {
      expect(report.status).toBe('NOTHING_SURVIVED');
      expect(report.client_token).toBeNull();
      expect(report.operations).toEqual([]);
      expect(report.next_seq).toBe(1);
      expect(report.approx_write_to_inspection_ms).toBeNull();
    }
  });

  it('records delay between write and interruption from both stored timestamp and operator input', () => {
    const raw = JSON.stringify({ ...makeProbeSnapshot(), probe_written_at: '2026-12-25T12:00:00.000Z' });
    const report = summarizeProbe(raw, 'localStorage', PROBE_STORAGE_KEY, '2026-12-25T12:00:04.750Z', '4.7');
    expect(report.written_at).toBe('2026-12-25T12:00:00.000Z');
    expect(report.approx_write_to_inspection_ms).toBe(4750);
    expect(report.recorded_delay_ms).toBe(4700);
    expect(parseDelaySeconds('')).toBeNull();
    expect(parseDelaySeconds('0')).toBe(0);
    expect(parseDelaySeconds('-1')).toBeNull();
  });

  it('uses the expected probe database and key names', () => {
    expect(PROBE_DB_NAME).toBe('apex-seb-survival-v1');
    expect(PROBE_STORAGE_KEY).toBe('apex.journal.v1.00000000-0000-4000-8000-000000000001');
  });
});
