import { OneMemError } from "./errors.ts";

export interface ClientOptions {
  /** Address of the hub, for example `http://127.0.0.1:8080`. */
  baseUrl: string;
  /** API token. An embedded hub needs none. */
  token?: string;
  /** Limit for one attempt; 30 seconds by default. */
  timeoutMs?: number;
  /** Attempts for a request that failed for a transient reason; 3 by default, 1 turns retries off. */
  maxAttempts?: number;
  /** Replaces the global `fetch`. */
  fetch?: typeof fetch;
}

export interface CallOptions {
  /** Cancels the call and its retries. */
  signal?: AbortSignal;
  /** Overrides the client's limit for one attempt. */
  timeoutMs?: number;
}

export interface HttpRequest {
  method: "GET" | "POST" | "PUT";
  path: string;
  query?: Record<string, string | number | undefined>;
  body?: unknown;
  headers?: Record<string, string>;
}

const BASE_DELAY_MS = 200;
const MAX_DELAY_MS = 5_000;
const MAX_RESPONSE_BYTES = 16 * 1024 * 1024;

/** Sends requests and retries transient failures. Every request it is given must be safe to repeat. */
export class Transport {
  readonly #base: string;
  readonly #token: string | undefined;
  readonly #timeoutMs: number;
  readonly #maxAttempts: number;
  readonly #fetch: typeof fetch;

  constructor(options: ClientOptions) {
    const base = options.baseUrl.replace(/\/+$/, "");
    if (!/^https?:\/\//.test(base)) throw new TypeError("onemem: baseUrl must be an http or https URL");
    this.#base = base;
    this.#token = options.token;
    this.#timeoutMs = options.timeoutMs ?? 30_000;
    this.#maxAttempts = Math.max(1, options.maxAttempts ?? 3);
    this.#fetch = options.fetch ?? ((input, init) => fetch(input, init));
  }

  async send<T>(request: HttpRequest, user: string | undefined, options: CallOptions = {}): Promise<T> {
    for (let attempt = 1; ; attempt++) {
      try {
        return await this.#once<T>(request, user, options);
      } catch (error) {
        if (!(error instanceof OneMemError) || !error.retryable || attempt >= this.#maxAttempts) throw error;
        const wait = retryDelay(attempt, error.retryAfterMs);
        if (wait === undefined) throw error;
        await sleep(wait, options.signal);
      }
    }
  }

  async #once<T>(request: HttpRequest, user: string | undefined, options: CallOptions): Promise<T> {
    const url = new URL(this.#base + request.path);
    for (const [name, value] of Object.entries(request.query ?? {})) {
      if (value !== undefined && value !== "") url.searchParams.set(name, String(value));
    }
    const headers: Record<string, string> = { Accept: "application/json", ...request.headers };
    if (this.#token) headers["Authorization"] = `Bearer ${this.#token}`;
    if (user !== undefined) headers["X-OneMem-User"] = user;
    const init: RequestInit = { method: request.method, headers, redirect: "error" };
    if (request.body !== undefined) {
      headers["Content-Type"] = "application/json";
      init.body = JSON.stringify(request.body);
    }
    const timeout = AbortSignal.timeout(options.timeoutMs ?? this.#timeoutMs);
    init.signal = options.signal ? AbortSignal.any([options.signal, timeout]) : timeout;

    let response: Response;
    let text: string;
    try {
      response = await this.#fetch(url, init);
      text = await readText(response);
    } catch (cause) {
      if (cause instanceof OneMemError) throw cause;
      // The caller cancelled: give them their own reason, not a hub error.
      options.signal?.throwIfAborted();
      const reason = timeout.aborted ? "timed out" : cause instanceof Error ? cause.message : String(cause);
      throw new OneMemError(0, "hub_unreachable", `${request.method} ${request.path}: ${reason}`, { cause });
    }
    const decoded = parse(text);
    if (!response.ok) throw decodeError(response, decoded, text);
    if (typeof decoded !== "object" || decoded === null) {
      throw new OneMemError(response.status, "decode_failed", "the response is not a JSON object");
    }
    return decoded as T;
  }
}

/** Reads a body up to the limit, so a wrong address cannot fill the memory of the agent. */
async function readText(response: Response): Promise<string> {
  if (!response.body) return "";
  const reader = response.body.getReader();
  const decoder = new TextDecoder();
  let text = "";
  let size = 0;
  for (;;) {
    const { done, value } = await reader.read();
    if (done) return text + decoder.decode();
    size += value.byteLength;
    if (size > MAX_RESPONSE_BYTES) {
      await reader.cancel();
      throw new OneMemError(response.status, "response_too_large", `the response exceeds ${MAX_RESPONSE_BYTES} bytes`);
    }
    text += decoder.decode(value, { stream: true });
  }
}

function parse(text: string): unknown {
  try {
    return JSON.parse(text);
  } catch {
    return undefined;
  }
}

function decodeError(response: Response, decoded: unknown, text: string): OneMemError {
  const body = (decoded as { error?: { code?: string; message?: string; request_id?: string; details?: unknown } } | undefined)?.error;
  const seconds = Number(response.headers.get("Retry-After") ?? NaN);
  return new OneMemError(response.status, body?.code ?? "http_error", body?.message ?? text.slice(0, 400), {
    requestId: body?.request_id ?? response.headers.get("X-Request-Id") ?? undefined,
    details: body?.details,
    retryAfterMs: Number.isFinite(seconds) ? seconds * 1000 : undefined,
  });
}

/** Exponential backoff with jitter, or undefined when the hub asks for more patience than is useful. */
function retryDelay(attempt: number, retryAfterMs: number | undefined): number | undefined {
  if (retryAfterMs) return retryAfterMs > MAX_DELAY_MS ? undefined : retryAfterMs;
  const backoff = Math.min(MAX_DELAY_MS, BASE_DELAY_MS * 2 ** (attempt - 1));
  return backoff / 2 + (Math.random() * backoff) / 2;
}

function sleep(ms: number, signal: AbortSignal | undefined): Promise<void> {
  return new Promise((resolve, reject) => {
    signal?.throwIfAborted();
    const stop = () => {
      clearTimeout(timer);
      reject(signal?.reason);
    };
    const timer = setTimeout(() => {
      signal?.removeEventListener("abort", stop);
      resolve();
    }, ms);
    signal?.addEventListener("abort", stop, { once: true });
  });
}
