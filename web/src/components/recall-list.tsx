import { useQuery } from '@tanstack/react-query'
import { Empty, Failure, Loading } from '@/components/states'
import { Badge } from '@/components/ui/badge'
import { Card } from '@/components/ui/card'
import { listMemories, listRecalls, newestRecalls, type MemoryKind, type RecallTrace } from '@/lib/api'
import { formatTime } from '@/lib/utils'

const listed: MemoryKind[] = ['fact', 'decision', 'lesson']

/** What the agent was given: the traces keep ids, so the text is what is stored now. */
async function recallsWithText(session: string, turn: string | undefined, signal: AbortSignal) {
  const { recalls } = await listRecalls({ session_id: session, turn_id: turn }, signal)
  const text = new Map<string, string>()
  await Promise.all(listed.map(async (kind) => {
    const ids = [...new Set(recalls.flatMap((r) => r.items.filter((i) => i.kind === kind).map((i) => i.id)))].slice(0, 200)
    if (!ids.length) return
    const { memories } = await listMemories({ kind, ids: ids.join(','), limit: 200 }, signal)
    for (const m of memories) text.set(m.id, m.content)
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
const Unread = ({ kind, id }: { kind: string; id: string }) => (
  <span className="text-muted">
    {kind === 'event' ? 'A message from an earlier turn' : listed.some((k) => k === kind) ? 'No longer stored' : 'Text not shown here'}{' '}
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
              <span className="min-w-0 break-words">{text.get(item.id) ?? <Unread kind={item.kind} id={item.id} />}</span>
            </li>
          ))}
        </ol>
      ) : <p className="text-sm text-muted">Nothing was found.</p>}
    </Card>
  )
}
