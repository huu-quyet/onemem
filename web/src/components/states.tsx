import type { ReactNode } from 'react'
import { Button } from '@/components/ui/button'

export const Loading = () => <p role="status" className="p-4 text-sm text-muted">Loading…</p>

export const Empty = ({ children }: { children: ReactNode }) => <p className="p-4 text-sm text-muted">{children}</p>

export const Failure = ({ error, retry }: { error: Error; retry?: () => void }) => (
  <div role="alert" className="flex flex-wrap items-center gap-3 p-4 text-sm text-danger">
    <span>{error.message}</span>
    {retry && <Button onClick={retry}>Try again</Button>}
  </div>
)
