import { useInfiniteQuery } from '@tanstack/react-query'
import type { ReactNode } from 'react'
import { MemoryItem } from '@/components/memory-item'
import { Empty, Failure, Loading } from '@/components/states'
import { Button } from '@/components/ui/button'
import { Card } from '@/components/ui/card'
import { listMemories, type MemoryFilter } from '@/lib/api'

export function MemoryList({ filter, empty }: { filter: MemoryFilter; empty: ReactNode }) {
  const list = useInfiniteQuery({
    queryKey: ['memories', filter],
    queryFn: ({ pageParam, signal }) => listMemories({ ...filter, cursor: pageParam }, signal),
    initialPageParam: undefined as string | undefined,
    getNextPageParam: (page) => page.next_cursor,
  })
  if (list.error && !list.data) return <Failure error={list.error} retry={list.refetch} />
  if (!list.data) return <Loading />
  const memories = list.data.pages.flatMap((p) => p.memories)
  if (!memories.length) return <Empty>{empty}</Empty>
  return (
    <div className="space-y-3">
      <Card><ul className="divide-y divide-line">{memories.map((m) => <MemoryItem key={m.id} memory={m} />)}</ul></Card>
      {list.error && <Failure error={list.error} retry={list.refetch} />}
      {list.hasNextPage && <Button disabled={list.isFetchingNextPage} onClick={() => list.fetchNextPage()}>Show older</Button>}
    </div>
  )
}
