/** A request the hub refused, or that never got an answer. */
export class OneMemError extends Error {
  /** HTTP status; 0 when the hub gave no answer. */
  readonly status: number;
  /** Stable machine code, for example `insufficient_scope` or `hub_unreachable`. */
  readonly code: string;
  readonly requestId: string | undefined;
  readonly details: unknown;
  /** What the hub asked a rate-limited caller to wait. */
  readonly retryAfterMs: number | undefined;

  constructor(
    status: number,
    code: string,
    message: string,
    extra: { requestId?: string | undefined; details?: unknown; retryAfterMs?: number | undefined; cause?: unknown } = {},
  ) {
    super(`onemem: ${code}: ${message}`, { cause: extra.cause });
    this.name = "OneMemError";
    this.status = status;
    this.code = code;
    this.requestId = extra.requestId;
    this.details = extra.details;
    this.retryAfterMs = extra.retryAfterMs;
  }

  /** Whether the same request may succeed later. */
  get retryable(): boolean {
    return this.status === 0 || [429, 502, 503, 504].includes(this.status);
  }
}
