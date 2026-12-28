import { useNavigate, useSearch } from '@tanstack/react-router'
import type { FormEvent } from 'react'
import { MemoryList } from '@/components/memory-list'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs'
import type { MemoryKind } from '@/lib/api'

const kinds: [MemoryKind, string, string[]][] = [
  ['fact', 'Facts', ['current', 'past']],
  ['decision', 'Decisions', ['accepted', 'proposed', 'rejected', 'superseded']],
  ['lesson', 'Lessons', []],
  ['candidate', 'Candidates', ['pending', 'accepted', 'rejected', 'merged']],
]

export function MemoryPage() {
  const { kind = 'fact', status, q } = useSearch({ from: '/memory' })
  const navigate = useNavigate()
  const show = (search: { kind: MemoryKind; status?: string; q?: string }) => navigate({ to: '/memory', search })

  function find(e: FormEvent<HTMLFormElement>) {
    e.preventDefault()
    show({ kind, status, q: String(new FormData(e.currentTarget).get('q')).trim() || undefined })
  }
  return (
    <>
      <h1 className="text-xl font-semibold">Memory</h1>
      <Tabs value={kind} onValueChange={(next) => show({ kind: next as MemoryKind, q })}>
        <TabsList aria-label="Kind of memory">
          {kinds.map(([value, name]) => <TabsTrigger key={value} value={value}>{name}</TabsTrigger>)}
        </TabsList>
        {kinds.map(([value, name, statuses]) => (
          <TabsContent key={value} value={value} className="space-y-4 pt-4">
            <div className="flex flex-wrap items-center gap-3">
              <form key={q} onSubmit={find} role="search" className="flex min-w-64 flex-1 gap-2">
                <Input name="q" type="search" aria-label={`Search ${name.toLowerCase()}`} placeholder="Contains…" defaultValue={q} />
                <Button type="submit">Search</Button>
              </form>
              {statuses.length > 0 && (
                <label className="flex items-center gap-2 text-sm">
                  Status
                  <select value={status ?? ''} onChange={(e) => show({ kind: value, q, status: e.target.value || undefined })}
                    className="h-9 rounded-md border border-line bg-card px-2">
                    <option value="">any</option>
                    {statuses.map((s) => <option key={s}>{s}</option>)}
                  </select>
                </label>
              )}
            </div>
            <MemoryList filter={{ kind: value, status, q }} empty={q || status ? 'Nothing matches.' : `No ${name.toLowerCase()} yet.`} />
          </TabsContent>
        ))}
      </Tabs>
    </>
  )
}
