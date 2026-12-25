import { useQuery } from '@tanstack/react-query'
import { useState } from 'react'
import { Empty, Failure, Loading } from '@/components/states'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { explore, type StoredMemory } from '@/lib/api'
import { formatTime } from '@/lib/utils'

/** One stored memory. Its text is data that anybody may have written: it is only ever shown as text. */
export function MemoryItem({ memory }: { memory: StoredMemory }) {
  const [linked, setLinked] = useState(false)
  const names = [memory.subject, memory.object].filter(Boolean).join(', ')
  return (
    <li className="space-y-2 p-4">
      <p className="break-words whitespace-pre-wrap">{memory.content || '(empty)'}</p>
      {memory.rationale && <p className="text-sm break-words text-muted">Why: {memory.rationale}</p>}
      {memory.guard && <p className="text-sm break-words text-muted">Next time: {memory.guard}</p>}
      {memory.replaces && <p className="text-sm break-words text-muted">Before: {memory.replaces}</p>}
      <div className="flex flex-wrap items-center gap-2 text-xs text-muted">
        <Badge strong={memory.status === 'current' || memory.status === 'accepted'}>{memory.status}</Badge>
        {memory.topic && <Badge>{memory.topic}</Badge>}
        <span>{Math.round(memory.confidence * 100)}% sure</span>
        <time dateTime={memory.created_at}>{formatTime(memory.created_at)}</time>
        {memory.valid_to && <span>until {formatTime(memory.valid_to)}</span>}
        {memory.kind === 'fact' && names && (
          <Button variant="ghost" className="h-7 px-2 text-xs" aria-expanded={linked} onClick={() => setLinked(!linked)}>
            {linked ? 'Hide connections' : 'Show connections'}
          </Button>
        )}
      </div>
      {memory.kind === 'candidate' && memory.status === 'pending' && (
        <p className="text-xs text-muted">
          Approve it on the server: <code className="rounded bg-hover px-1 py-0.5 break-all text-ink">onemem candidates approve {memory.id}</code>
        </p>
      )}
      {linked && <Connections about={names} self={memory.id} />}
    </li>
  )
}

function Connections({ about, self }: { about: string; self: string }) {
  const { data, error, refetch } = useQuery({ queryKey: ['explore', about], queryFn: ({ signal }) => explore(about, signal) })
  if (error) return <Failure error={error} retry={refetch} />
  if (!data) return <Loading />
  const facts = data.facts.filter((f) => f.id !== self)
  if (!facts.length) return <Empty>Nothing else is connected to {about}.</Empty>
  return (
    <ul aria-label={`Connected to ${about}`} className="space-y-1 border-l-2 border-line pl-3 text-sm">
      {facts.map((f) => (
        <li key={f.id} className="break-words">{f.content} <span className="text-xs text-muted">through {f.via}</span></li>
      ))}
    </ul>
  )
}
