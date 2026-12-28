import type { ComponentProps } from 'react'
import { cn } from '@/lib/utils'

export const Input = ({ className, ...props }: ComponentProps<'input'>) => (
  <input className={cn('h-9 w-full rounded-md border border-line bg-card px-3 text-sm placeholder:text-muted', className)} {...props} />
)
