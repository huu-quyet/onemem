import { Link, useSearch } from '@tanstack/react-router'
import { SessionList } from '@/components/session-list'

export function SessionsPage() {
  const { agent } = useSearch({ from: '/sessions' })
  return (
    <>
      <h1 className="text-xl font-semibold">Sessions</h1>
      {agent && (
        <p className="text-sm text-muted">
          Only {agent}. <Link to="/sessions" search={{}} className="text-ink underline underline-offset-4">Show every agent</Link>
        </p>
      )}
      <SessionList key={agent} agent={agent} />
    </>
  )
}
