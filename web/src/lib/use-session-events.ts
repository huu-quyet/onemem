import { useCallback, useEffect, useRef, useState } from 'react'
import { listEvents, type MemoryEvent } from '@/lib/api'

const pollEvery = 5000

/**
 * The events of a session in order, a page at a time. After the last page it asks for
 * newer events, which are only ever added at the end. Mount it again for another turn.
 */
export function useSessionEvents(session: string, turn?: string) {
  const [events, setEvents] = useState<MemoryEvent[]>([])
  const [more, setMore] = useState(true)
  const [error, setError] = useState<Error | null>(null)
  const after = useRef<number | undefined>(undefined)
  const running = useRef<AbortController | null>(null)

  const load = useCallback(async () => {
    if (running.current) return
    const call = new AbortController()
    running.current = call
    try {
      const page = await listEvents(session, { turn_id: turn, after_seq: after.current }, call.signal)
      if (call.signal.aborted) return
      if (page.events.length) {
        after.current = page.events[page.events.length - 1].seq ?? after.current
        setEvents((old) => [...old, ...page.events])
      }
      setMore(page.next_after_seq !== undefined)
      setError(null)
    } catch (cause) {
      if (!call.signal.aborted) setError(cause as Error)
    } finally {
      if (running.current === call) running.current = null
    }
  }, [session, turn])

  useEffect(() => {
    void load()
    return () => {
      running.current?.abort()
      running.current = null
    }
  }, [load])

  useEffect(() => {
    if (more) return
    const timer = setInterval(() => { if (!document.hidden) void load() }, pollEvery)
    return () => clearInterval(timer)
  }, [more, load])

  return { events, more, error, load }
}
