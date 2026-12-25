import { clsx, type ClassValue } from 'clsx'
import { twMerge } from 'tailwind-merge'

export const cn = (...inputs: ClassValue[]) => twMerge(clsx(inputs))

const dateTime = new Intl.DateTimeFormat(undefined, { dateStyle: 'medium', timeStyle: 'medium' })
const clock = new Intl.DateTimeFormat(undefined, { timeStyle: 'medium' })
const number = new Intl.NumberFormat()

export const formatTime = (iso?: string | null) => (iso ? dateTime.format(new Date(iso)) : '')
export const formatClock = (iso?: string | null) => (iso ? clock.format(new Date(iso)) : '')
export const formatNumber = (n: number) => number.format(n)
