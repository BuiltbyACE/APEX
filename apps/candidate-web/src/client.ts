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

function credHeader(credential: string): Record<string, string> {
  return credential ? { 'X-Device-Credential': credential } : {};
}

export class EdgeClient {
  private readonly fetchImpl: typeof fetch;

  constructor(private readonly opts: EdgeClientOptions) {
    this.fetchImpl = opts.fetchImpl ?? fetch;
  }

  /**
   * Builds request headers with the SEB Config Key hash header
   * (X-SafeExamBrowser-ConfigKeyHash = lowercase hex SHA-256 of the absolute
   * request URL without fragment followed by the Config Key). Never sends the
   * raw Config Key on the wire.
   */
  private async headers(absoluteURL: string, extra: Record<string, string> = {}): Promise<HeadersInit> {
    const h: Record<string, string> = { ...extra };
    if (this.opts.configKey) {
      const hashInput = absoluteURL.split('#')[0] + this.opts.configKey;
      const digest = await globalThis.crypto.subtle.digest('SHA-256', new TextEncoder().encode(hashInput));
      const hex = Array.from(new Uint8Array(digest), (b) => b.toString(16).padStart(2, '0')).join('');
      h['X-SafeExamBrowser-ConfigKeyHash'] = hex;
    }
    return h;
  }

  private async post<T>(path: string, body: unknown, extra: Record<string, string> = {}): Promise<T> {
    const url = this.opts.baseURL + path;
    const resp = await this.fetchImpl(url, {
      method: 'POST',
      headers: await this.headers(url, { 'Content-Type': 'application/json', ...extra }),
      body: JSON.stringify(body),
    });
    if (!resp.ok) {
      // Drain body without echoing it into error messages (untrusted error text).
      await resp.text();
      throw new Error(`${path} returned ${resp.status}`);
    }
    return (await resp.json()) as T;
  }

  private async get<T>(path: string, extra: Record<string, string> = {}): Promise<T> {
    const url = this.opts.baseURL + path;
    const resp = await this.fetchImpl(url, { headers: await this.headers(url, extra) });
    if (!resp.ok) {
      await resp.text();
      throw new Error(`${path} returned ${resp.status}`);
    }
    return (await resp.json()) as T;
  }

  authenticate(sittingCode: string): Promise<AuthenticateResponse> {
    return this.post('/api/v1/sittings/authenticate', { sitting_code: sittingCode });
  }

  syncState(sittingID: string, credential: string): Promise<SittingSyncState> {
    return this.get(`/api/v1/sittings/${encodeURIComponent(sittingID)}`, credHeader(credential));
  }

  async sendAnswers(sittingID: string, batch: AnswerBatch, credential?: string): Promise<AnswerAck> {
    this.opts.validator.assert('answer-batch', batch);
    const extra = credHeader(credential || batch.client_token);
    const ack = await this.post<AnswerAck>(`/api/v1/sittings/${encodeURIComponent(sittingID)}/answers`, batch, extra);
    this.opts.validator.assert('answer-ack', ack);
    return ack;
  }

  async submit(sittingID: string, req: SubmitRequest, credential?: string): Promise<Receipt> {
    this.opts.validator.assert('submit-request', req);
    const extra = credHeader(credential || req.client_token);
    const receipt = await this.post<Receipt>(`/api/v1/sittings/${encodeURIComponent(sittingID)}/submit`, req, extra);
    this.opts.validator.assert('receipt', receipt);
    return receipt;
  }

  async sendEvents(sittingID: string, batch: EventBatch, credential?: string): Promise<EventAck> {
    this.opts.validator.assert('event-batch', batch);
    const extra = credHeader(credential || batch.client_token);
    const ack = await this.post<EventAck>(`/api/v1/sittings/${encodeURIComponent(sittingID)}/events`, batch, extra);
    this.opts.validator.assert('event-ack', ack);
    return ack;
  }
}
