import { useQuery, useQueryClient } from '@tanstack/react-query'
import { Link, Outlet } from '@tanstack/react-router'
import { useState } from 'react'
import { Failure, Loading } from '@/components/states'
import { Button } from '@/components/ui/button'
import { getUiSession, signOut } from '@/lib/api'
import { SignIn } from '@/pages/sign-in'

const pages = [['/', 'Overview'], ['/sessions', 'Sessions'], ['/memory', 'Memory']] as const

export function Layout() {
  const client = useQueryClient()
  const [leaving, setLeaving] = useState<Error | null>(null)
  const { data, error, refetch } = useQuery({ queryKey: ['ui-session'], queryFn: getUiSession, staleTime: 60_000 })
  if (error && !data) return <Failure error={error} retry={refetch} />
  if (!data) return <Loading />
  if (!data.signed_in) return <SignIn />

  async function leave() {
    setLeaving(null)
    try {
      await signOut()
    } catch (cause) {
      setLeaving(cause as Error)
      return
    }
    client.clear()
    await refetch()
  }
  return (
    <div className="mx-auto max-w-6xl px-4 pb-16">
      <a href="#main" className="sr-only focus:not-sr-only focus:absolute focus:top-2 focus:left-2 focus:bg-card focus:p-2">Skip to content</a>
      <header className="flex flex-wrap items-center gap-x-6 gap-y-2 py-4">
        <span className="flex items-center gap-2 font-semibold"><img src="/ui/icon.svg" alt="" className="size-7" />OneMem</span>
        <nav aria-label="Main" className="flex gap-1">
          {pages.map(([to, name]) => (
            <Link key={to} to={to} activeOptions={{ exact: to === '/' }}
              className="rounded-md px-3 py-1.5 text-sm font-medium text-muted hover:bg-hover hover:text-ink aria-[current=page]:bg-hover aria-[current=page]:text-ink">
              {name}
            </Link>
          ))}
        </nav>
        <div className="ml-auto flex items-center gap-3 text-xs text-muted">
          {data.user && <span>{data.user}</span>}
          <span>{data.version}</span>
          {data.needs_token && <Button onClick={leave}>Sign out</Button>}
        </div>
      </header>
      {leaving && <Failure error={leaving} retry={leave} />}
      <main id="main" tabIndex={-1} className="space-y-6 outline-none"><Outlet /></main>
    </div>
  )
}
