import type { ComponentProps } from 'react'
import { cn } from '@/lib/utils'

export function Badge({ className, strong, ...props }: ComponentProps<'span'> & { strong?: boolean }) {
  return (
    <span
      className={cn('inline-flex items-center rounded px-1.5 py-0.5 text-xs font-medium whitespace-nowrap',
        strong ? 'bg-signal text-on-signal' : 'border border-line text-muted', className)}
      {...props}
    />
  )
}
