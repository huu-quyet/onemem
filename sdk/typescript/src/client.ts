import { OneMemError } from "./errors.ts";
import type {
  CompactRequest,
  CompactResponse,
  CompactionJob,
  CompactionJobAccepted,
  Event,
  ExploreRequest,
  FeedbackRequest,
  ForgetRequest,
  ForgetResponse,
  Habit,
  LinkedFact,
  MemoriesReceipt,
  MemoriesRequest,
  ProfileResponse,
  RecallRequest,
  RecallResponse,
  RecallTrace,
  Receipt,
  RunSummary,
  SessionsResponse,
} from "./schema.ts";
import { Transport, type CallOptions, type ClientOptions } from "./transport.ts";

export interface HabitQuery {
  kind?: string;
  type?: string;
  agent_id?: string;
  scope_key?: string;
  /** RFC 3339. */
  since?: string;
  min_count?: number;
  /** Entities per kind. */
  limit?: number;
}

export interface RecallsQuery {
  session_id?: string;
  agent_id?: string;
  /** The ids the recall was given, to find what one turn or run was answered with. */
  turn_id?: string;
  run_id?: string;
  /** `next_before` of the previous page. */
  before?: string;
  limit?: number;
}

export interface SessionsQuery {
  agent_id?: string;
  host_session_id?: string;
  /** RFC 3339. */
  from?: string;
  to?: string;
  cursor?: string;
  limit?: number;
}

/**
 * The outcome of a compaction. With a `job_id` it still runs in the background
 * and there is no summary yet: `compactionJob` has the outcome.
 */
export type CompactResult = CompactResponse & Partial<Pick<CompactionJobAccepted, "job_id" | "status">>;

export interface EventsQuery {
  turn_id?: string;
  run_id?: string;
  after_seq?: number;
  limit?: number;
}

/**
 * Client for one OneMem hub. Requests and answers keep the field names of the
 * HTTP API. Every call retries transient failures and is safe to repeat.
 */
export class OneMem {
  readonly #transport: Transport;
  readonly #user: string | undefined;
  readonly #groups: string | undefined;

  constructor(options: ClientOptions | Transport, user?: string, groups?: readonly string[]) {
    this.#transport = options instanceof Transport ? options : new Transport(options);
    this.#user = user;
    this.#groups = groups?.length ? groups.join(" ") : undefined;
  }

  /**
   * A client that acts for one user of the tenant. The token must belong to a
   * service and carry `memory.delegate`. Take the id from your authenticated
   * session, never from model output.
   *
   * `groups` are your own ids of the groups the user belongs to, at most 32. They
   * give access to the skills and procedures of those groups. Take them from your
   * own records as well.
   */
  forUser(externalRef: string | number, options: { groups?: readonly string[] } = {}): OneMem {
    const ref = String(externalRef);
    const valid = /^[!-~]{1,200}$/;
    if (!valid.test(ref)) {
      throw new TypeError("onemem: the user id must be 1 to 200 printable ASCII characters without spaces");
    }
    if (options.groups?.some((group) => !valid.test(group))) {
      throw new TypeError("onemem: a group must be 1 to 200 printable ASCII characters without spaces");
    }
    return new OneMem(this.#transport, ref, options.groups);
  }

  /** Stores the messages of a turn. The hub extracts lasting facts from them later. */
  retain(input: string | MemoriesRequest, options?: CallOptions): Promise<MemoriesReceipt> {
    const { content, messages, ...rest } = typeof input === "string" ? { content: input } : input;
    if ((content === undefined) === (messages === undefined)) {
      throw new TypeError("onemem: retain needs content or messages, not both");
    }
    // With an id on every message, a retry cannot store it twice.
    const body: MemoriesRequest = {
      ...rest,
      messages: (messages ?? [{ role: "user" as const, content: content as string }]).map((m) => ({
        ...m,
        id: m.id || crypto.randomUUID(),
      })),
    };
    return this.#post("/v1/memories", body, options);
  }

  /** Appends journal events. A resend of a known `event_id` is reported as a duplicate. */
  remember(events: Event[], options?: CallOptions): Promise<Receipt> {
    return this.#post("/v1/events", { events }, options);
  }

  /** Finds the memories that matter for a question. With `include_context` it also returns text for a prompt. */
  recall(input: string | RecallRequest, options?: CallOptions): Promise<RecallResponse> {
    return this.#post("/v1/recall", typeof input === "string" ? { query: input } : input, options);
  }

  /** Judges what a recall returned. */
  async feedback(input: FeedbackRequest, options?: CallOptions): Promise<void> {
    await this.#post("/v1/feedback", input, options);
  }

  /** Lists what earlier recalls returned, newest first. */
  recalls(query: RecallsQuery = {}, options?: CallOptions): Promise<{ recalls: RecallTrace[]; next_before?: string }> {
    return this.#get("/v1/recalls", query, options);
  }

  /** Forgets memories. Unlike the HTTP API it only previews unless `dry_run` is false. */
  forget(input: ForgetRequest, options?: CallOptions): Promise<ForgetResponse> {
    return this.#post("/v1/forget", { ...input, dry_run: input.dry_run ?? true }, options, idempotencyKey());
  }

  /** Compacts one session into a summary, or keeps only its tail. */
  compact(input: CompactRequest, options?: CallOptions): Promise<CompactResult> {
    return this.#post("/v1/compact", input, options, idempotencyKey());
  }

  /** Reads a compaction that `compact` left running. Poll until `status` is `done` or `failed`. */
  compactionJob(jobId: string, options?: CallOptions): Promise<CompactionJob> {
    return this.#get(`/v1/compact/jobs/${encodeURIComponent(jobId)}`, {}, options);
  }

  /** The active profile of the user, or undefined when there is none. */
  async profile(agentId?: string, options?: CallOptions): Promise<ProfileResponse["profile"] | undefined> {
    try {
      const out = await this.#get<ProfileResponse>("/v1/profile", { agent_id: agentId }, options);
      return out.profile;
    } catch (error) {
      if (error instanceof OneMemError && error.code === "profile_not_found") return undefined;
      throw error;
    }
  }

  /** Follows the connections between facts from the names in `about`, nearest first. */
  async explore(input: ExploreRequest, options?: CallOptions): Promise<LinkedFact[]> {
    return (await this.#post<{ facts: LinkedFact[] }>("/v1/explore", input, options)).facts;
  }

  /** Counts the turns that used each entity, most used first within each kind. */
  async habits(query: HabitQuery = {}, options?: CallOptions): Promise<Habit[]> {
    return (await this.#get<{ habits: Habit[] }>("/v1/habits", query, options)).habits;
  }

  sessions(query: SessionsQuery = {}, options?: CallOptions): Promise<SessionsResponse> {
    return this.#get("/v1/sessions", query, options);
  }

  /** The agent executions of one session. */
  runs(sessionId: string, query: Omit<EventsQuery, "run_id"> = {}, options?: CallOptions): Promise<{ runs: RunSummary[]; next_after_seq?: number }> {
    return this.#get(`/v1/sessions/${encodeURIComponent(sessionId)}/runs`, query, options);
  }

  /** The journal of one session, in order. */
  events(sessionId: string, query: EventsQuery = {}, options?: CallOptions): Promise<{ events: Event[]; next_after_seq?: number }> {
    return this.#get(`/v1/sessions/${encodeURIComponent(sessionId)}/events`, query, options);
  }

  #get<T>(path: string, query: object, options?: CallOptions): Promise<T> {
    const request = { method: "GET" as const, path, query: query as Record<string, string | number | undefined>, headers: this.#acting() };
    return this.#transport.send<T>(request, this.#user, options);
  }

  #post<T>(path: string, body: unknown, options?: CallOptions, headers?: Record<string, string>): Promise<T> {
    return this.#transport.send<T>({ method: "POST", path, body, headers: { ...headers, ...this.#acting() } }, this.#user, options);
  }

  #acting(): Record<string, string> {
    return this.#groups === undefined ? {} : { "X-OneMem-Groups": this.#groups };
  }
}

/** One key per call, so its retries get the first answer back. */
function idempotencyKey(): Record<string, string> {
  return { "Idempotency-Key": crypto.randomUUID() };
}
