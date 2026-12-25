import type { AnswerOperation } from './contracts.js';

const DOMAIN = 'APEX-ANSWERS-V1';
const encoder = new TextEncoder();

/** Winning operation per question: greatest (epoch, seq). */
export function winningAnswers(sittingID: string, ops: AnswerOperation[]): Map<string, AnswerOperation> {
  const winners = new Map<string, AnswerOperation>();
  for (const op of ops) {
    if (op.sitting_id !== sittingID) continue;
    const cur = winners.get(op.question_id);
    if (!cur || op.epoch > cur.epoch || (op.epoch === cur.epoch && op.seq > cur.seq)) {
      winners.set(op.question_id, op);
    }
  }
  return winners;
}

/** Byte stream defined in contracts/README.md (canonical answer hash v1). */
export function canonicalAnswerBytes(sittingID: string, winners: Map<string, AnswerOperation>): Uint8Array {
  const questionIDs = [...winners.keys()].sort((a, b) => {
    const ab = encoder.encode(a);
    const bb = encoder.encode(b);
    for (let i = 0; i < Math.min(ab.length, bb.length); i++) {
      if (ab[i] !== bb[i]) return ab[i] - bb[i];
    }
    return ab.length - bb.length;
  });

  const parts: Uint8Array[] = [encoder.encode(DOMAIN), u32(sittingID), u32Int(questionIDs.length)];
  for (const qid of questionIDs) {
    const op = winners.get(qid)!;
    const epochSeq = new Uint8Array(16);
    const view = new DataView(epochSeq.buffer);
    view.setBigUint64(0, BigInt(op.epoch), false);
    view.setBigUint64(8, BigInt(op.seq), false);
    parts.push(u32(qid), u32(op.value), epochSeq);
  }
  const total = parts.reduce((n, p) => n + p.length, 0);
  const out = new Uint8Array(total);
  let offset = 0;
  for (const p of parts) {
    out.set(p, offset);
    offset += p.length;
  }
  return out;
}

export async function canonicalAnswerHash(sittingID: string, ops: AnswerOperation[]): Promise<string> {
  if (!sittingID) throw new Error('empty sitting_id');
  const bytes = canonicalAnswerBytes(sittingID, winningAnswers(sittingID, ops));
  const digest = await crypto.subtle.digest('SHA-256', bytes.buffer as ArrayBuffer);
  return [...new Uint8Array(digest)].map((b) => b.toString(16).padStart(2, '0')).join('');
}

function u32Int(n: number): Uint8Array {
  const out = new Uint8Array(4);
  new DataView(out.buffer).setUint32(0, n, false);
  return out;
}

function u32(s: string): Uint8Array {
  const encoded = encoder.encode(s);
  const out = new Uint8Array(4 + encoded.length);
  new DataView(out.buffer).setUint32(0, encoded.length, false);
  out.set(encoded, 4);
  return out;
}
