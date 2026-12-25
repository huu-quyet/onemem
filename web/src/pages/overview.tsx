import { useQuery } from '@tanstack/react-query'
import { Link } from '@tanstack/react-router'
import { SessionList } from '@/components/session-list'
import { Empty, Failure, Loading } from '@/components/states'
import { Card } from '@/components/ui/card'
import { getOverview, type MemoryKind } from '@/lib/api'
import { formatNumber, formatTime } from '@/lib/utils'

export function OverviewPage() {
  const { data, error, refetch } = useQuery({ queryKey: ['overview'], queryFn: ({ signal }) => getOverview(signal), refetchInterval: 5000 })
  if (error && !data) return <Failure error={error} retry={refetch} />
  if (!data) return <Loading />
  const tiles: [string, number, MemoryKind, string?][] = [
    ['Facts in force', data.facts, 'fact', 'current'],
    ['Waiting for approval', data.pending_candidates, 'candidate', 'pending'],
    ['Accepted decisions', data.decisions, 'decision', 'accepted'],
    ['Lessons', data.lessons, 'lesson'],
  ]
  return (
    <>
      <h1 className="text-xl font-semibold">Overview</h1>
      {error && <Failure error={error} retry={refetch} />}
      <ul className="grid grid-cols-2 gap-3 lg:grid-cols-4">
        {tiles.map(([name, count, kind, status]) => (
          <li key={name}>
            <Link to="/memory" search={{ kind, status }} className="block rounded-lg border border-line bg-card p-4 hover:bg-hover">
              <span className="block text-2xl font-semibold tabular-nums">{formatNumber(count)}</span>
              <span className="text-sm text-muted">{name}</span>
            </Link>
          </li>
        ))}
      </ul>
      <section className="space-y-3">
        <h2 className="font-semibold">Agents</h2>
        <Card className="overflow-x-auto">
          {data.agents.length ? (
            <table className="w-full text-left text-sm">
              <thead className="text-xs text-muted">
                <tr>{['Agent', 'Sessions', 'Events', 'Last active'].map((h) => <th key={h} scope="col" className="px-4 py-2 font-medium">{h}</th>)}</tr>
              </thead>
              <tbody className="divide-y divide-line border-t border-line">
                {data.agents.map((a) => (
                  <tr key={a.agent_id}>
                    <th scope="row" className="px-4 py-2 font-medium">
                      <Link to="/sessions" search={{ agent: a.agent_id }} className="underline underline-offset-4">{a.agent_id}</Link>
                    </th>
                    <td className="px-4 py-2 tabular-nums">{formatNumber(a.sessions)}</td>
                    <td className="px-4 py-2 tabular-nums">{formatNumber(a.events)}</td>
                    <td className="px-4 py-2 whitespace-nowrap">{formatTime(a.last_active)}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          ) : <Empty>No agent has stored anything yet.</Empty>}
        </Card>
      </section>
      <section className="space-y-3">
        <h2 className="font-semibold">Latest sessions</h2>
        <SessionList first={5} />
      </section>
    </>
  )
}
