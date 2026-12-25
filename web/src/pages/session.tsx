import { useQuery } from '@tanstack/react-query'
import { Link, useNavigate, useParams, useSearch } from '@tanstack/react-router'
import { EventList } from '@/components/event-list'
import { MemoryList } from '@/components/memory-list'
import { RecallList } from '@/components/recall-list'
import { Empty, Failure, Loading } from '@/components/states'
import { Badge } from '@/components/ui/badge'
import { Card } from '@/components/ui/card'
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs'
import { listRuns, type MemoryKind, type RunSummary } from '@/lib/api'
import { formatNumber, formatTime } from '@/lib/utils'

const written: [MemoryKind, string][] = [['fact', 'Facts'], ['candidate', 'Candidates'], ['decision', 'Decisions'], ['lesson', 'Lessons']]

export function SessionPage() {
  const { sessionId } = useParams({ from: '/sessions/$sessionId' })
  const { turn, tab = 'events' } = useSearch({ from: '/sessions/$sessionId' })
  const navigate = useNavigate()
  const runs = useQuery({
    queryKey: ['runs', sessionId], queryFn: ({ signal }) => listRuns(sessionId, signal),
    refetchInterval: (query) => ((query.state.data?.length ?? 0) > 200 ? 30_000 : 5000),
  })
  const place = `${sessionId}/${turn ?? ''}`
  return (
    <>
      <div>
        <h1 className="text-xl font-semibold">Session</h1>
        <p className="font-mono text-xs break-all text-muted">{sessionId}</p>
      </div>
      <div className="grid items-start gap-6 lg:grid-cols-[18rem_minmax(0,1fr)]">
        <nav aria-label="Turns" className="space-y-2">
          <h2 className="font-semibold">Turns and runs</h2>
          {runs.error && !runs.data ? <Failure error={runs.error} retry={runs.refetch} />
            : !runs.data ? <Loading />
            : <>{runs.error && <Failure error={runs.error} retry={runs.refetch} />}<Turns session={sessionId} runs={runs.data} selected={turn} tab={tab} /></>}
        </nav>
        <Tabs value={tab} onValueChange={(next) => navigate({ to: '/sessions/$sessionId', params: { sessionId }, search: { turn, tab: next } })}>
          <TabsList aria-label={turn ? `Turn ${turn}` : 'Whole session'}>
            <TabsTrigger value="events">Events</TabsTrigger>
            <TabsTrigger value="recalls">Recalled</TabsTrigger>
            {written.map(([kind, name]) => <TabsTrigger key={kind} value={kind}>{name}</TabsTrigger>)}
          </TabsList>
          <TabsContent value="events" className="pt-4"><EventList key={place} session={sessionId} turn={turn} /></TabsContent>
          <TabsContent value="recalls" className="pt-4"><RecallList session={sessionId} turn={turn} /></TabsContent>
          {written.map(([kind, name]) => (
            <TabsContent key={kind} value={kind} className="pt-4">
              <MemoryList filter={{ kind, session_id: sessionId, turn_id: turn }} empty={`No ${name.toLowerCase()} were written from here.`} />
            </TabsContent>
          ))}
        </Tabs>
      </div>
    </>
  )
}

function Turns({ session, runs, selected, tab }: { session: string; runs: RunSummary[]; selected?: string; tab: string }) {
  const turns = Map.groupBy(runs.filter((r) => r.turn_id), (r) => r.turn_id as string)
  if (!turns.size) return <Empty>The events of this session name no turns.</Empty>
  const style = 'block border-l-2 border-transparent px-3 py-2 text-sm -outline-offset-2 hover:bg-hover aria-[current=true]:border-ink aria-[current=true]:bg-hover'
  return (
    <Card className="max-h-[70vh] overflow-y-auto">
      <ul className="divide-y divide-line">
        <li>
          <Link to="/sessions/$sessionId" params={{ sessionId: session }} search={{ tab }} className={style}
            activeProps={{ 'aria-current': undefined }} aria-current={!selected}>Whole session</Link>
        </li>
        {[...turns].map(([id, parts]) => {
          const errors = parts.reduce((n, r) => n + r.tool_errors, 0)
          return (
            <li key={id}>
              <Link to="/sessions/$sessionId" params={{ sessionId: session }} search={{ turn: id, tab }} className={style}
                activeProps={{ 'aria-current': undefined }} aria-current={selected === id}>
                <span className="block truncate font-medium">{id}</span>
                <span className="block text-xs text-muted">
                  {formatTime(parts[0].started_at)} · {formatNumber(parts.reduce((n, r) => n + r.events, 0))} events
                  {errors > 0 && <span className="text-danger"> · {errors} failed</span>}
                </span>
                {parts.filter((r) => r.run_id).map((r) => (
                  <span key={r.run_id} className="mt-1 flex items-center gap-1.5 text-xs text-muted">
                    <Badge>{r.agent_id}</Badge><span className="truncate font-mono">{r.run_id}</span>
                  </span>
                ))}
              </Link>
            </li>
          )
        })}
      </ul>
    </Card>
  )
}
