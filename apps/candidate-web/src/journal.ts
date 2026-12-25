import type {
  AnswerAck,
  AnswerBatch,
  AnswerOperation,
  AuthenticateResponse,
  SittingSyncState,
} from './contracts.js';

export type SaveState = 'SAVED' | 'NOT_SAVED_YET' | 'NOT_YET_RECEIVED' | 'TRANSFER_REQUIRED' | 'CONFLICT_PENDING_REVIEW';

/** Minimal synchronous durable key-value store (localStorage or a file adapter). */
export interface DurableStorage {
  getItem(key: string): string | null;
  setItem(key: string, value: string): void;
}

export interface JournalSnapshot {
  sitting_id: string;
  client_token: string;
  epoch: number;
  ack_seq: number;
  operations: AnswerOperation[];
}

/** localStorage key for a sitting's durable journal (also holds the client token). */
export const JOURNAL_STORAGE_PREFIX = 'apex.journal.v1.';
export function journalStorageKey(sittingID: string): string {
  return JOURNAL_STORAGE_PREFIX + sittingID;
}

export class DurableJournal {
  private snapshot: JournalSnapshot;
  private nextSeq = 1;
  private state: SaveState = 'NOT_SAVED_YET';
  private submitted = false;

  constructor(
    private readonly storage: DurableStorage,
    private readonly sittingID: string,
    private readonly now: () => string,
  ) {
    const raw = storage.getItem(journalStorageKey(sittingID));
    if (raw) {
      this.snapshot = JSON.parse(raw) as JournalSnapshot;
      if (this.snapshot.sitting_id !== sittingID) throw new Error('journal sitting_id mismatch');
      this.nextSeq = 1;
      for (const op of this.snapshot.operations) {
        if (op.seq >= this.nextSeq) this.nextSeq = op.seq + 1;
      }
    } else {
      this.snapshot = { sitting_id: sittingID, client_token: '', epoch: 1, ack_seq: 0, operations: [] };
    }
  }

  get clientToken(): string { return this.snapshot.client_token; }
  get epoch(): number { return this.snapshot.epoch; }
  get ackSeq(): number { return this.snapshot.ack_seq; }
  get operations(): readonly AnswerOperation[] { return this.snapshot.operations; }
  get saveState(): SaveState { return this.state; }
  get isSubmitted(): boolean { return this.submitted; }
  get hasClientToken(): boolean { return /^[0-9a-fA-F-]{36}$/.test(this.snapshot.client_token); }

  /** Persists the client token returned by the server (same-client proof). */
  adoptAuthentication(resp: AuthenticateResponse): void {
    this.snapshot.client_token = resp.client_token;
    this.snapshot.epoch = resp.epoch;
    this.persist();
  }

  /**
   * Resume rule: ask server for highest committed seq, replay journal entries
   * above it, and number new operations after the highest of server and journal.
   */
  resume(state: SittingSyncState): AnswerOperation[] {
    this.snapshot.epoch = state.active_epoch;
    const localMax = this.snapshot.operations.reduce((m, op) => Math.max(m, op.seq), 0);
    this.nextSeq = Math.max(state.highest_committed_seq, localMax) + 1;
    if (state.ack_seq > this.snapshot.ack_seq) this.snapshot.ack_seq = state.ack_seq;
    this.persist();
    return this.snapshot.operations.filter((op) => op.seq > state.highest_committed_seq);
  }

  /** Writes a full-value operation to durable storage before any network send. */
  recordAnswer(questionID: string, value: string): AnswerOperation {
    const op: AnswerOperation = {
      sitting_id: this.sittingID,
      epoch: this.snapshot.epoch,
      seq: this.nextSeq++,
      question_id: questionID,
      value,
      client_time: this.now(),
    };
    this.snapshot.operations.push(op);
    this.state = 'NOT_SAVED_YET';
    this.persist();
    return op;
  }

  pendingOperations(): AnswerOperation[] {
    return this.snapshot.operations.filter((op) => op.seq > this.snapshot.ack_seq);
  }

  buildAnswerBatch(batchID: string): AnswerBatch | null {
    const operations = this.pendingOperations();
    if (operations.length === 0) return null;
    return {
      batch_id: batchID,
      sitting_id: this.sittingID,
      epoch: this.snapshot.epoch,
      client_token: this.snapshot.client_token,
      operations,
    };
  }

  /** An unacknowledged or failed send never displays "Saved". */
  markSendFailed(): void {
    if (this.state !== 'TRANSFER_REQUIRED' && this.state !== 'CONFLICT_PENDING_REVIEW') {
      this.state = this.pendingOperations().length > 0 ? 'NOT_YET_RECEIVED' : 'NOT_SAVED_YET';
    }
  }

  applyAck(ack: AnswerAck): void {
    if (ack.ack_seq > this.snapshot.ack_seq) {
      this.snapshot.ack_seq = ack.ack_seq;
      this.persist();
    }
    if (ack.status === 'TRANSFER_REQUIRED') {
      this.state = 'TRANSFER_REQUIRED';
      return;
    }
    if (ack.conflicts.length > 0) {
      this.state = 'CONFLICT_PENDING_REVIEW';
      return;
    }
    if (ack.status === 'ACCEPTED' && this.pendingOperations().length === 0) {
      this.state = 'SAVED';
    } else {
      this.state = 'NOT_YET_RECEIVED';
    }
  }

  markSubmitted(): void {
    this.submitted = true;
    this.persist();
  }

  private persist(): void {
    this.storage.setItem(journalStorageKey(this.sittingID), JSON.stringify(this.snapshot));
  }
}
