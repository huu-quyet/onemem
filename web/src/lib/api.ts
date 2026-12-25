import type {
  AgentActivity, Event as MemoryEvent, LinkedFact, RecallTrace, RunSummary, SessionsResponse, StoredMemory,
} from '../../../sdk/typescript/src/schema'

export type { AgentActivity, LinkedFact, MemoryEvent, RecallTrace, RunSummary, StoredMemory }
export type MemoryKind = StoredMemory['kind']
export type Session = SessionsResponse['sessions'][number]

export interface Overview {
  facts: number
  pending_candidates: number
  decisions: number
  lessons: number
  recalls: number
  agents: AgentActivity[]
}

export interface UiSession {
  signed_in: boolean
  needs_token: boolean
  user: string
  version: string
}

export class ApiError extends Error {
  readonly status: number

  constructor(status: number, message: string) {
    super(message)
    this.status = status
  }
}

let onRefused = () => {}

/** Called when the server refuses this session, so that the page can ask it who is signed in. */
export const whenRefused = (call: () => void) => { onRefused = call }

type Params = Record<string, string | number | undefined>

function withParams(path: string, params: Params = {}) {
  const query = new URLSearchParams()
  for (const [name, value] of Object.entries(params)) {
    if (value !== undefined && value !== '') query.set(name, String(value))
  }
  const text = query.toString()
  return text ? `${path}?${text}` : path
}

async function send<T>(url: string, init?: RequestInit): Promise<T> {
  let res: Response
  try {
    res = await fetch(url, init)
  } catch (cause) {
    if (init?.signal?.aborted) throw cause
    throw new ApiError(0, 'The server does not answer.')
  }
  if (!res.ok) {
    if (res.status === 401 || res.status === 403) onRefused()
    const body = await res.json().catch(() => null)
    throw new ApiError(res.status, body?.error?.message ?? `The server answered ${res.status}.`)
  }
  return res.status === 204 ? (undefined as T) : res.json()
}

const read = <T>(path: string, params?: Params, signal?: AbortSignal) =>
  send<T>(withParams(`/ui/api/${path}`, params), { signal })

const post = <T>(url: string, body: unknown, signal?: AbortSignal) =>
  send<T>(url, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body), signal })

export const getUiSession = () => send<UiSession>('/ui/session')
export const signIn = (token: string, user: string) => post<void>('/ui/session', { token, user })
export const signOut = () => send<void>('/ui/session', { method: 'DELETE' })

export const getOverview = (signal?: AbortSignal) => read<Overview>('overview', {}, signal)

export const listSessions = (params: { agent_id?: string; cursor?: string }, signal?: AbortSignal) =>
  read<{ sessions: Session[]; next_cursor?: string }>('sessions', params, signal)

export const listEvents = (session: string, params: { turn_id?: string; after_seq?: number }, signal?: AbortSignal) =>
  read<{ events: MemoryEvent[]; next_after_seq?: number }>(`sessions/${session}/events`, { ...params, limit: 200 }, signal)

/** Every run of a session, up to a number that a page can still show. */
export async function listRuns(session: string, signal?: AbortSignal): Promise<RunSummary[]> {
  const runs: RunSummary[] = []
  let after: number | undefined
  do {
    const page = await read<{ runs: RunSummary[]; next_after_seq?: number }>(
      `sessions/${session}/runs`, { after_seq: after, limit: 200 }, signal)
    runs.push(...page.runs)
    after = page.next_after_seq
  } while (after !== undefined && runs.length < 2000)
  return runs
}

export interface MemoryFilter {
  kind: MemoryKind
  status?: string
  q?: string
  session_id?: string
  turn_id?: string
  ids?: string
  limit?: number
  cursor?: string
}

export const listMemories = (params: MemoryFilter, signal?: AbortSignal) =>
  read<{ memories: StoredMemory[]; next_cursor?: string }>('memories', { ...params }, signal)

export const newestRecalls = 20

export const listRecalls = (params: { session_id: string; turn_id?: string }, signal?: AbortSignal) =>
  read<{ recalls: RecallTrace[] }>('recalls', { ...params, limit: newestRecalls }, signal)

export const explore = (about: string, signal?: AbortSignal) =>
  post<{ facts: LinkedFact[] }>('/ui/api/explore', { about, depth: 2, limit: 20 }, signal)
