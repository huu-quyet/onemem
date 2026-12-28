import { useQuery } from '@tanstack/react-query'
import { Empty, Failure, Loading } from '@/components/states'
import { Badge } from '@/components/ui/badge'
import { Card } from '@/components/ui/card'
import { listMemories, listRecalls, newestRecalls, type MemoryKind, type RecallTrace } from '@/lib/api'
import { formatTime } from '@/lib/utils'

/** The most ids the server takes in one request. */
const idsPerRequest = 200

/**
 * The list that holds the text of a recalled item. A fact is traced under its stored kind, such as
 * preference or event. The other kinds are in no list, and a habit's id is not even a UUID.
 */
function listOf(kind: string): MemoryKind | undefined {
  if (kind === 'decision' || kind === 'lesson') return kind
  return ['profile', 'habit', 'skill', 'procedure'].includes(kind) ? undefined : 'fact'
}

/** What the agent was given: the traces keep ids, so the text is what is stored now. */
async function recallsWithText(session: string, turn: string | undefined, signal: AbortSignal) {
  const { recalls } = await listRecalls({ session_id: session, turn_id: turn }, signal)
  const text = new Map<string, string>()
  const items = recalls.flatMap((r) => r.items)
  await Promise.all((['fact', 'decision', 'lesson'] as const).map(async (kind) => {
    const ids = [...new Set(items.filter((i) => listOf(i.kind) === kind).map((i) => i.id))]
    for (let from = 0; from < ids.length; from += idsPerRequest) {
      const batch = ids.slice(from, from + idsPerRequest).join(',')
      const { memories } = await listMemories({ kind, ids: batch, limit: idsPerRequest }, signal)
      for (const m of memories) text.set(m.id, m.content)
    }
  }))
  return { recalls, text }
}

export function RecallList({ session, turn }: { session: string; turn?: string }) {
  const { data, error, refetch } = useQuery({
    queryKey: ['recalls', session, turn], queryFn: ({ signal }) => recallsWithText(session, turn, signal), refetchInterval: 5000,
  })
  if (error && !data) return <Failure error={error} retry={refetch} />
  if (!data) return <Loading />
  if (!data.recalls.length) return <Empty>No recall was recorded here.</Empty>
  return (
    <div className="space-y-3">
      {error && <Failure error={error} retry={refetch} />}
      <ul className="space-y-3">
        {data.recalls.map((r) => <li key={r.trace_id}><Recall trace={r} text={data.text} /></li>)}
      </ul>
      {data.recalls.length === newestRecalls && <p className="text-xs text-muted">The newest {newestRecalls} recalls.</p>}
    </div>
  )
}

/** A trace names more kinds than can be listed, and what was forgotten since has no text. */
const Unread = ({ item: { kind, id, sources } }: { item: RecallTrace['items'][number] }) => (
  <span className="text-muted">
    {kind === 'event' && sources?.includes('event_fts') // a raw message, not a fact of this kind
      ? 'A message from an earlier turn'
      : listOf(kind) ? 'No longer stored' : 'Text not shown here'}{' '}
    <span className="font-mono text-xs">{id}</span>
  </span>
)

function Recall({ trace, text }: { trace: RecallTrace; text: Map<string, string> }) {
  return (
    <Card className="p-4">
      <p className="mb-2 flex flex-wrap gap-2 text-xs text-muted">
        <time dateTime={trace.created_at}>{formatTime(trace.created_at)}</time>
        <span>{Math.round(trace.latency_ms)} ms</span>
        {trace.cache && <Badge>cached</Badge>}
        {trace.degraded?.map((d) => <Badge key={d}>{d}</Badge>)}
        {trace.feedback.map((f, i) => <Badge key={i}>{f.verdict}</Badge>)}
      </p>
      {trace.items.length ? (
        <ol className="space-y-1.5 text-sm">
          {trace.items.map((item) => (
            <li key={`${item.kind}-${item.id}`} className="flex gap-2">
              <Badge className="self-start">{item.kind}</Badge>
              <span className="min-w-0 break-words">{text.get(item.id) ?? <Unread item={item} />}</span>
            </li>
          ))}
        </ol>
      ) : <p className="text-sm text-muted">Nothing was found.</p>}
    </Card>
  )
}
