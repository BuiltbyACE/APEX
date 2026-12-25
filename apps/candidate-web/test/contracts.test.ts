import { readFileSync } from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { describe, expect, it } from 'vitest';
import { loadValidator, type AnswerOperation } from '../src/contracts.js';
import { canonicalAnswerBytes, canonicalAnswerHash } from '../src/hash.js';

const here = path.dirname(fileURLToPath(import.meta.url));
const fixturesDir = path.resolve(here, '..', '..', '..', 'contracts', 'fixtures', 'v1');

describe('shared JSON Schema contract cases', () => {
  const v = loadValidator();
  const fixture = JSON.parse(readFileSync(path.join(fixturesDir, 'contract-cases.json'), 'utf8'));

  it('loads all v1 schemas', () => {
    expect(v.names.length).toBe(15);
  });

  it('agrees with Go on every shared valid/invalid case', () => {
    expect(fixture.cases.length).toBeGreaterThanOrEqual(20);
    for (const tc of fixture.cases) {
      expect(v.validate(tc.schema, tc.data), `${tc.name}: ${v.errors(tc.schema)}`).toBe(tc.valid);
    }
  });
});

describe('shared canonical answer hash vectors', () => {
  const fixture = JSON.parse(readFileSync(path.join(fixturesDir, 'answer-hash.json'), 'utf8'));

  for (const tc of fixture.cases) {
    it(tc.name, async () => {
      const hash = await canonicalAnswerHash(tc.sitting_id, tc.operations as AnswerOperation[]);
      expect(hash).toBe(tc.expected_hash);
    });
  }

  it('produces the documented domain-prefixed byte stream', async () => {
    const tc = fixture.cases.find((c: { name: string }) => c.name === 'single');
    const bytes = canonicalAnswerBytes(tc.sitting_id, new Map(
      (tc.operations as AnswerOperation[]).map((op) => [op.question_id, op]),
    ));
    const hex = Buffer.from(bytes).toString('hex');
    expect(hex).toBe('415045582d414e53574552532d5631' +
      '0000002431313131313131312d313131312d343131312d383131312d313131313131313131313131' +
      '000000010000002461616161616161612d616161612d346161612d386161612d616161616161616161616131' +
      '00000002343200000000000000010000000000000001');
    expect(await canonicalAnswerHash(tc.sitting_id, tc.operations)).toBe(tc.expected_hash);
  });
});
