import { useInfiniteQuery } from '@tanstack/react-query'
import { Link } from '@tanstack/react-router'
import { Empty, Failure, Loading } from '@/components/states'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Card } from '@/components/ui/card'
import { listSessions } from '@/lib/api'
import { formatNumber, formatTime } from '@/lib/utils'

export function SessionList({ agent, first }: { agent?: string; first?: number }) {
  const list = useInfiniteQuery({
    queryKey: ['sessions', agent],
    queryFn: ({ pageParam, signal }) => listSessions({ agent_id: agent, cursor: pageParam }, signal),
    initialPageParam: undefined as string | undefined,
    getNextPageParam: (page) => page.next_cursor,
    // Older pages do not change, so only a list on its first page follows the server.
    refetchInterval: (query) => ((query.state.data?.pages.length ?? 0) > 1 ? false : 5000),
  })
  if (list.error && !list.data) return <Failure error={list.error} retry={list.refetch} />
  if (!list.data) return <Loading />
  const sessions = list.data.pages.flatMap((p) => p.sessions).slice(0, first)
  if (!sessions.length) return <Empty>No sessions yet. They appear once an agent stores something.</Empty>
  return (
    <div className="space-y-3">
      <Card>
        <ul aria-label="Sessions" className="divide-y divide-line">
          {sessions.map((s) => (
            <li key={s.id}>
              <Link to="/sessions/$sessionId" params={{ sessionId: s.id }} search={{}}
                className="flex flex-wrap items-center gap-x-4 gap-y-1 px-4 py-3 text-sm -outline-offset-2 hover:bg-hover">
                <time dateTime={s.started_at} className="font-medium tabular-nums">{formatTime(s.started_at)}</time>
                <Badge>{s.agent_id}</Badge>
                <span className="text-muted">{formatNumber(s.last_seq + 1)} events</span>
                <span className="text-muted">{s.status}</span>
                <span className="ml-auto max-w-full truncate font-mono text-xs text-muted">{s.host_session_id}</span>
              </Link>
            </li>
          ))}
        </ul>
      </Card>
      {list.error && <Failure error={list.error} retry={list.refetch} />}
      {!first && list.hasNextPage && (
        <Button disabled={list.isFetchingNextPage} onClick={() => list.fetchNextPage()}>Show older</Button>
      )}
    </div>
  )
}
