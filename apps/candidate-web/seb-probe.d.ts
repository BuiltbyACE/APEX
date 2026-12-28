export interface ProbeOperation {
  sitting_id: string;
  epoch: number;
  seq: number;
  question_id: string;
  value: string;
  client_time: string;
}

export interface ProbeSnapshot {
  sitting_id: string;
  client_token: string;
  epoch: number;
  ack_seq: number;
  operations: ProbeOperation[];
  probe_written_at?: string;
}

export type ProbeBackend = 'localStorage' | 'indexedDB-strict';

export interface ProbeWriteResult {
  backend: ProbeBackend;
  storage_key: string;
  written_at: string;
  write_duration_ms: number;
  durability: string | null;
}

export interface SurvivalReport {
  backend: ProbeBackend;
  storage_key: string;
  status: 'SURVIVED' | 'NOTHING_SURVIVED' | 'UNREADABLE';
  client_token: string | null;
  epoch: number | null;
  ack_seq: number | null;
  operations: string[];
  next_seq: number;
  pending_seqs: number[];
  written_at: string | null;
  inspected_at: string;
  approx_write_to_inspection_ms: number | null;
  recorded_delay_ms: number | null;
  durability: string | null;
}

export interface ProbeStorage {
  getItem(key: string): string | null;
  setItem(key: string, value: string): void;
}

export interface ProbeIDBRequest<T> {
  result: T;
  error: unknown;
  onsuccess: (() => void) | null;
  onerror: (() => void) | null;
  onupgradeneeded: (() => void) | null;
}

export interface ProbeIDBObjectStore {
  put(value: unknown, key: string): ProbeIDBRequest<unknown>;
  get(key: string): ProbeIDBRequest<unknown>;
}

export interface ProbeIDBTransaction {
  durability?: string;
  objectStore(name: string): ProbeIDBObjectStore;
  oncomplete: (() => void) | null;
  onerror: (() => void) | null;
  onabort: (() => void) | null;
}

export interface ProbeIDBDatabase {
  createObjectStore(name: string): void;
  objectStoreNames: { contains(name: string): boolean };
  transaction(
    storeName: string,
    mode: 'readonly' | 'readwrite',
    options?: { durability?: 'strict' | 'relaxed' | 'default' },
  ): ProbeIDBTransaction;
  close(): void;
}

export interface ProbeIDBFactory {
  open(name: string, version?: number): ProbeIDBRequest<ProbeIDBDatabase>;
}

export const PROBE_DB_NAME: string;
export const PROBE_STORE: string;
export const PROBE_DB_VERSION: number;
export const PROBE_SITTING_ID: string;
export const PROBE_CLIENT_TOKEN: string;
export const PROBE_Q1: string;
export const PROBE_Q2: string;
export const PROBE_STORAGE_KEY: string;

export function makeProbeSnapshot(): ProbeSnapshot;
export function writeLocalProbe(
  storage: ProbeStorage,
  key: string,
  snapshot: ProbeSnapshot,
  clock?: () => number,
): ProbeWriteResult;
export function writeIndexedDBStrictProbe(
  factory: ProbeIDBFactory,
  key: string,
  snapshot: ProbeSnapshot,
  clock?: () => number,
): Promise<ProbeWriteResult>;
export function summarizeProbe(
  raw: string | null,
  backend: ProbeBackend,
  key: string,
  inspectedAt: string,
  recordedDelaySeconds?: string,
  durability?: string | null,
): SurvivalReport;
export function readLocalProbe(
  storage: ProbeStorage,
  key: string,
  inspectedAt?: string,
  recordedDelaySeconds?: string,
): SurvivalReport;
export function readIndexedDBStrictProbe(
  factory: ProbeIDBFactory,
  key: string,
  inspectedAt?: string,
  recordedDelaySeconds?: string,
): Promise<SurvivalReport>;
export function parseDelaySeconds(value?: string): number | null;
