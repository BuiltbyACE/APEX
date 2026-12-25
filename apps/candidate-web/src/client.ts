import type {
  AnswerAck,
  AnswerBatch,
  AuthenticateResponse,
  EventAck,
  EventBatch,
  Receipt,
  SittingSyncState,
  SubmitRequest,
} from './contracts.js';
import type { SchemaValidator } from './contracts.js';

export interface EdgeClientOptions {
  baseURL: string;
  configKey?: string;
  fetchImpl?: typeof fetch;
  validator: SchemaValidator;
}

export class EdgeClient {
  private readonly fetchImpl: typeof fetch;

  constructor(private readonly opts: EdgeClientOptions) {
    this.fetchImpl = opts.fetchImpl ?? fetch;
  }

  private headers(extra: Record<string, string> = {}): HeadersInit {
    const h: Record<string, string> = { ...extra };
    if (this.opts.configKey) h['X-SEB-Config-Key'] = this.opts.configKey;
    return h;
  }

  private async post<T>(path: string, body: unknown, extra: Record<string, string> = {}): Promise<T> {
    const resp = await this.fetchImpl(this.opts.baseURL + path, {
      method: 'POST',
      headers: this.headers({ 'Content-Type': 'application/json', ...extra }),
      body: JSON.stringify(body),
    });
    if (!resp.ok) {
      throw new Error(`${path} returned ${resp.status}: ${await resp.text()}`);
    }
    return (await resp.json()) as T;
  }

  private async get<T>(path: string): Promise<T> {
    const resp = await this.fetchImpl(this.opts.baseURL + path, { headers: this.headers() });
    if (!resp.ok) {
      throw new Error(`${path} returned ${resp.status}: ${await resp.text()}`);
    }
    return (await resp.json()) as T;
  }

  authenticate(sittingCode: string): Promise<AuthenticateResponse> {
    return this.post('/api/v1/sittings/authenticate', { sitting_code: sittingCode });
  }

  syncState(sittingID: string): Promise<SittingSyncState> {
    return this.get(`/api/v1/sittings/${encodeURIComponent(sittingID)}`);
  }

  async sendAnswers(sittingID: string, batch: AnswerBatch): Promise<AnswerAck> {
    this.opts.validator.assert('answer-batch', batch);
    const ack = await this.post<AnswerAck>(`/api/v1/sittings/${encodeURIComponent(sittingID)}/answers`, batch);
    this.opts.validator.assert('answer-ack', ack);
    return ack;
  }

  async submit(sittingID: string, req: SubmitRequest): Promise<Receipt> {
    this.opts.validator.assert('submit-request', req);
    const receipt = await this.post<Receipt>(`/api/v1/sittings/${encodeURIComponent(sittingID)}/submit`, req);
    this.opts.validator.assert('receipt', receipt);
    return receipt;
  }

  async sendEvents(sittingID: string, batch: EventBatch): Promise<EventAck> {
    this.opts.validator.assert('event-batch', batch);
    const ack = await this.post<EventAck>(`/api/v1/sittings/${encodeURIComponent(sittingID)}/events`, batch);
    this.opts.validator.assert('event-ack', ack);
    return ack;
  }
}
