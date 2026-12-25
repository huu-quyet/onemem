import { useVirtualizer } from '@tanstack/react-virtual'
import { useEffect, useRef, useState } from 'react'
import { Empty, Failure, Loading } from '@/components/states'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Card } from '@/components/ui/card'
import type { MemoryEvent } from '@/lib/api'
import { useSessionEvents } from '@/lib/use-session-events'
import { formatClock, formatNumber } from '@/lib/utils'

const longText = 600

/** Only the rows on screen are in the page, so a session of any length scrolls. */
export function EventList({ session, turn }: { session: string; turn?: string }) {
  const { events, more, error, load } = useSessionEvents(session, turn)
  const box = useRef<HTMLDivElement>(null)
  const rows = useVirtualizer({
    count: events.length, getScrollElement: () => box.current, estimateSize: () => 88, overscan: 8,
    getItemKey: (i) => events[i].event_id,
  })
  const items = rows.getVirtualItems()
  const last = items.length ? items[items.length - 1].index : -1
  useEffect(() => {
    if (more && !error && events.length && last >= events.length - 20) void load()
  }, [more, error, events.length, last, load])

  if (!events.length) {
    if (error) return <Failure error={error} retry={load} />
    return more ? <Loading /> : <Empty>No events.</Empty>
  }
  return (
    <Card>
      <div ref={box} tabIndex={0} role="region" aria-label="Events" className="h-[70vh] overflow-y-auto -outline-offset-2">
        <ol className="relative" style={{ height: rows.getTotalSize() }}>
          {items.map((row) => (
            <li key={row.key} data-index={row.index} ref={rows.measureElement} aria-posinset={row.index + 1}
              aria-setsize={more ? -1 : events.length}
              className="absolute inset-x-0 top-0 border-b border-line p-4" style={{ transform: `translateY(${row.start}px)` }}>
              <EventRow event={events[row.index]} />
            </li>
          ))}
        </ol>
      </div>
      <p className="border-t border-line px-4 py-2 text-xs text-muted">
        {formatNumber(events.length)} events{more ? ' so far; scroll for more' : ''}
      </p>
      {error && <Failure error={error} retry={load} />}
    </Card>
  )
}

function eventText(e: MemoryEvent) {
  if (e.content) return e.content
  if (e.tool?.input) return JSON.stringify(e.tool.input, null, 2)
  return e.tool?.error ?? e.compaction?.summary ?? e.session?.cwd ?? ''
}

function EventRow({ event }: { event: MemoryEvent }) {
  const [open, setOpen] = useState(false)
  const text = eventText(event)
  const long = text.length > longText
  const failed = event.tool?.ok === false
  return (
    <article className="space-y-1.5">
      <header className="flex flex-wrap items-center gap-2 text-xs text-muted">
        <span className="font-mono tabular-nums">#{event.seq}</span>
        <Badge strong={event.role === 'user'}>{event.role ?? event.kind}</Badge>
        {event.role && event.kind !== 'turn' && <Badge>{event.kind}</Badge>}
        {event.tool?.name && <span className="font-mono">{event.tool.name}</span>}
        {failed && <span className="font-medium text-danger">failed</span>}
        {event.decision?.status && <Badge>{event.decision.status}</Badge>}
        <time dateTime={event.ts} className="ml-auto">{formatClock(event.ts)}</time>
      </header>
      {text && (
        <p className={`text-sm break-words whitespace-pre-wrap ${event.tool ? 'font-mono text-xs' : ''}`}>
          {long && !open ? `${text.slice(0, longText)}…` : text}
        </p>
      )}
      {long && (
        <Button variant="ghost" className="h-7 px-2 text-xs" aria-expanded={open} onClick={() => setOpen(!open)}>
          {open ? 'Show less' : `Show all ${formatNumber(text.length)} characters`}
        </Button>
      )}
    </article>
  )
}
