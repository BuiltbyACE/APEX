import type {
  AnswerAck,
  AnswerBatch,
  AnswerOperation,
  AuthenticateResponse,
  Receipt,
  SittingSyncState,
  SubmitRequest,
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
  submitted?: boolean;
  receipt?: Receipt | null;
  submission_id?: string;
  review_pending_seqs?: number[];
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
      this.snapshot = { sitting_id: sittingID, client_token: '', epoch: 1, ack_seq: 0, operations: [], review_pending_seqs: [] };
    }
    this.snapshot.review_pending_seqs = Array.from(new Set(this.snapshot.review_pending_seqs ?? [])).sort((a, b) => a - b);
    this.submitted = Boolean(this.snapshot.submitted || this.snapshot.receipt);
    this.refreshResumeSaveState();
  }

  get clientToken(): string { return this.snapshot.client_token; }
  get epoch(): number { return this.snapshot.epoch; }
  get ackSeq(): number { return this.snapshot.ack_seq; }
  get operations(): readonly AnswerOperation[] { return this.snapshot.operations; }
  get saveState(): SaveState { return this.state; }
  get isSubmitted(): boolean { return this.submitted; }
  get submissionReceipt(): Receipt | null { return this.snapshot.receipt ?? null; }
  get hasClientToken(): boolean { return /^[0-9a-fA-F-]{36}$/.test(this.snapshot.client_token); }

  /** Persists the device credential returned by the server (resume proof). */
  adoptAuthentication(resp: AuthenticateResponse): void {
    this.snapshot.client_token = resp.device_credential;
    this.snapshot.epoch = resp.epoch;
    this.persist();
  }

  /**
   * Resume rule: ask server for highest committed seq, replay journal entries
   * above it, and number new operations after the highest of server and journal.
   * If the server already holds a receipt for this sitting (including a deadline
   * Finalize), adopt it durably and never replay operations into it.
   */
  resume(state: SittingSyncState): AnswerOperation[] {
    this.snapshot.epoch = state.active_epoch;
    const localMax = this.snapshot.operations.reduce((m, op) => Math.max(m, op.seq), 0);
    this.nextSeq = Math.max(state.highest_committed_seq, localMax) + 1;
    if (state.ack_seq > this.snapshot.ack_seq) this.snapshot.ack_seq = state.ack_seq;
    if (state.receipt) {
      this.snapshot.receipt = state.receipt;
      this.snapshot.submitted = true;
      this.submitted = true;
      if (state.receipt.status === 'SUBMITTED') {
        this.snapshot.review_pending_seqs = [];
      }
    }
    this.persist();
    if (this.submitted) {
      this.state = (state.receipt ? state.receipt.status === 'AWAITING_REVIEW' : false) || this.reviewPendingSeqs().length > 0 ? 'CONFLICT_PENDING_REVIEW' : 'SAVED';
      return [];
    }
    this.refreshResumeSaveState();
    return this.snapshot.operations.filter((op) => op.seq > state.highest_committed_seq);
  }

  private reviewPendingSeqs(): number[] { return this.snapshot.review_pending_seqs ?? []; }

  private refreshResumeSaveState(): void {
    if (this.state === 'TRANSFER_REQUIRED') return;
    const hasReview = this.reviewPendingSeqs().length > 0 || this.snapshot.receipt?.status === 'AWAITING_REVIEW';
    if (this.state === 'CONFLICT_PENDING_REVIEW' && hasReview) return;
    if (hasReview) { this.state = 'CONFLICT_PENDING_REVIEW'; return; }
    if (this.state === 'CONFLICT_PENDING_REVIEW') { this.state = 'NOT_YET_RECEIVED'; }
    this.state = this.submitted || this.pendingOperations().length === 0 ? 'SAVED' : 'NOT_YET_RECEIVED';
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
    return this.snapshot.operations.filter((op) => op.seq > this.snapshot.ack_seq && !this.reviewPendingSeqs().includes(op.seq));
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
    const prevReviewKey = JSON.stringify(this.reviewPendingSeqs());
    const prevAckSeq = this.snapshot.ack_seq;
    const reviewSet = new Set(this.reviewPendingSeqs());
    let sawAfterDeadline = false;
    for (const c of ack.conflicts) {
      if (c.reason === 'after_deadline') {
        reviewSet.add(c.seq);
        sawAfterDeadline = true;
      }
    }
    if (sawAfterDeadline) {
      this.snapshot.review_pending_seqs = Array.from(reviewSet).sort((a, b) => a - b);
    }
    if (ack.ack_seq > this.snapshot.ack_seq) {
      this.snapshot.ack_seq = ack.ack_seq;
    }
    if (ack.ack_seq > prevAckSeq || JSON.stringify(this.reviewPendingSeqs()) !== prevReviewKey) {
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
    if (this.reviewPendingSeqs().length > 0 || this.snapshot.receipt?.status === 'AWAITING_REVIEW') {
      this.state = 'CONFLICT_PENDING_REVIEW';
    } else if (ack.status === 'ACCEPTED' && this.pendingOperations().length === 0) {
      this.state = 'SAVED';
    } else {
      this.state = 'NOT_YET_RECEIVED';
    }
  }

  /**
   * Builds a stable submit request for this sitting. The submission_id is
   * generated once, persisted immediately, and reused across retries and page
   * reloads until a receipt is confirmed. Returns null without a client token.
   */
  buildSubmitRequest(): SubmitRequest | null {
    if (!this.hasClientToken) return null;
    if (!this.snapshot.submission_id) {
      this.snapshot.submission_id = globalThis.crypto.randomUUID();
      this.persist();
    }
    const finalSeq = this.snapshot.operations.reduce((m, op) => Math.max(m, op.seq), 0);
    return {
      submission_id: this.snapshot.submission_id,
      sitting_id: this.sittingID,
      epoch: this.snapshot.epoch,
      client_token: this.snapshot.client_token,
      final_seq: finalSeq,
      client_time: this.now(),
    };
  }

  markSubmitted(receipt?: Receipt): void {
    this.submitted = true;
    this.snapshot.submitted = true;
    if (receipt) this.snapshot.receipt = receipt;
    if (receipt && receipt.status === 'SUBMITTED') this.snapshot.review_pending_seqs = [];
    this.state = (receipt?.status ?? this.snapshot.receipt?.status) === 'AWAITING_REVIEW' ? 'CONFLICT_PENDING_REVIEW' : 'SAVED';
    this.persist();
  }

  private persist(): void {
    this.storage.setItem(journalStorageKey(this.sittingID), JSON.stringify(this.snapshot));
  }
}
