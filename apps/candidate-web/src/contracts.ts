import { readdirSync, readFileSync } from 'node:fs';
import { createRequire } from 'node:module';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import type { ValidateFunction } from 'ajv/dist/2020.js';

const require = createRequire(import.meta.url);
const Ajv2020 = require('ajv/dist/2020.js') as typeof import('ajv/dist/2020.js').default;
const addFormats = require('ajv-formats') as typeof import('ajv-formats').default;

const here = path.dirname(fileURLToPath(import.meta.url));

/** Default path to the single-source-of-truth JSON Schemas. */
export function defaultSchemasDir(): string {
  return path.resolve(here, '..', '..', '..', 'contracts', 'schemas', 'v1');
}

export interface SchemaValidator {
  readonly names: string[];
  validate(name: string, value: unknown): boolean;
  assert(name: string, value: unknown): void;
  errors(name: string): string;
}

/** Loads all v1 JSON Schemas and compiles them with draft 2020-12 semantics. */
export function loadValidator(dir = defaultSchemasDir()): SchemaValidator {
  const files = readdirSync(dir).filter((f) => f.endsWith('.schema.json'));
  const schemas = files.map((f) => JSON.parse(readFileSync(path.join(dir, f), 'utf8')));
  const ajv = new Ajv2020({ allErrors: true, strict: false });
  addFormats(ajv);
  // Register every schema (including definitions) before compiling any of them.
  for (const schema of schemas) ajv.addSchema(schema, schema.$id);
  const compiled = new Map<string, ValidateFunction>();
  for (const schema of schemas) {
    const short = path.basename(schema.$id, '.schema.json');
    compiled.set(short, ajv.getSchema(schema.$id)!);
  }
  return {
    names: [...compiled.keys()].sort(),
    validate(name: string, value: unknown): boolean {
      const fn = compiled.get(name);
      if (!fn) throw new Error(`unknown schema ${name}`);
      return Boolean(fn(value));
    },
    assert(name: string, value: unknown): void {
      if (!this.validate(name, value)) {
        throw new Error(`${name}: ${this.errors(name)}`);
      }
    },
    errors(name: string): string {
      const fn = compiled.get(name);
      return fn?.errors ? ajv.errorsText(fn.errors) : 'no errors';
    },
  };
}

export function utcNow(): string {
  return new Date().toISOString().replace(/\.\d{3}Z$/, '.000Z');
}

export interface AnswerOperation {
  sitting_id: string;
  epoch: number;
  seq: number;
  question_id: string;
  value: string;
  client_time: string;
}

export interface AnswerBatch {
  batch_id: string;
  sitting_id: string;
  epoch: number;
  client_token: string;
  operations: AnswerOperation[];
}

export interface AckConflict {
  sitting_id: string;
  epoch: number;
  seq: number;
  reason: string;
}

export interface AnswerAck {
  sitting_id: string;
  epoch: number;
  ack_seq: number;
  highest_committed_seq: number;
  status: 'ACCEPTED' | 'PARTIAL_CONFLICT' | 'REJECTED_EPOCH' | 'TRANSFER_REQUIRED';
  conflicts: AckConflict[];
  server_time: string;
}

export interface SubmitRequest {
  submission_id: string;
  sitting_id: string;
  epoch: number;
  client_token: string;
  final_seq: number;
  client_time: string;
}

export interface Receipt {
  submission_id: string;
  sitting_id: string;
  epoch: number;
  final_seq: number;
  answer_hash: string;
  submitted_at: string;
  status: 'SUBMITTED' | 'AWAITING_REVIEW';
  revision?: number;
}

export interface SittingSyncState {
  sitting_id: string;
  state: string;
  active_epoch: number;
  ack_seq: number;
  highest_committed_seq: number;
  answers: Record<string, string>;
  receipt: Receipt | null;
  server_time: string;
}

export interface EventEnvelope {
  event_id: string;
  event_type: string;
  schema_version: number;
  category: 'technical' | 'lifecycle' | 'observation' | 'staff_action';
  institution_id: string;
  exam_session_id: string;
  sitting_id: string;
  epoch: number;
  source: string;
  occurred_at: string;
  received_at?: string;
  payload: Record<string, unknown>;
}

export interface EventBatch {
  batch_id: string;
  sitting_id: string;
  client_token: string;
  events: EventEnvelope[];
}

export interface EventAck {
  sitting_id: string;
  accepted_event_ids: string[];
  conflicts: Array<{ event_id: string; reason: string }>;
  server_time: string;
}

export interface AuthenticateResponse {
  sitting_id: string;
  exam_session_id: string;
  device_credential: string;
  epoch: number;
  highest_committed_seq: number;
  state: string;
}

export interface TransferResponse {
  transfer_id: string;
  sitting_id: string;
  epoch: number;
  client_token: string;
  highest_committed_seq: number;
  transferred_at: string;
  staff_id: string;
  reason: string;
  device_credential?: string;
}
