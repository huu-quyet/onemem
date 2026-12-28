import { createRootRoute, createRoute, createRouter } from '@tanstack/react-router'
import { Layout } from '@/components/layout'
import { Empty, Failure } from '@/components/states'
import type { MemoryKind } from '@/lib/api'
import { MemoryPage } from '@/pages/memory'
import { OverviewPage } from '@/pages/overview'
import { SessionPage } from '@/pages/session'
import { SessionsPage } from '@/pages/sessions'

const text = (value: unknown) => (typeof value === 'string' && value ? value : typeof value === 'number' ? String(value) : undefined)
const oneOf = <T extends string>(value: unknown, allowed: readonly T[]) => allowed.find((a) => a === value)

const memoryKinds: readonly MemoryKind[] = ['fact', 'decision', 'lesson', 'candidate']
const sessionTabs = ['events', 'recalls', ...memoryKinds] as const

const root = createRootRoute({ component: Layout })
const overview = createRoute({ getParentRoute: () => root, path: '/', component: OverviewPage })
const sessions = createRoute({
  getParentRoute: () => root, path: '/sessions', component: SessionsPage,
  validateSearch: (s: Record<string, unknown>): { agent?: string } => ({ agent: text(s.agent) }),
})
const session = createRoute({
  getParentRoute: () => root, path: '/sessions/$sessionId', component: SessionPage,
  validateSearch: (s: Record<string, unknown>): { turn?: string; tab?: string } => ({ turn: text(s.turn), tab: oneOf(s.tab, sessionTabs) }),
})
const memory = createRoute({
  getParentRoute: () => root, path: '/memory', component: MemoryPage,
  validateSearch: (s: Record<string, unknown>): { kind?: MemoryKind; status?: string; q?: string } =>
    ({ kind: oneOf(s.kind, memoryKinds), status: text(s.status), q: text(s.q) }),
})

export const router = createRouter({
  routeTree: root.addChildren([overview, sessions, session, memory]),
  basepath: '/ui',
  defaultErrorComponent: ({ error }) => <Failure error={error instanceof Error ? error : new Error(String(error))} />,
  defaultNotFoundComponent: () => <Empty>There is no such page.</Empty>,
})

declare module '@tanstack/react-router' {
  interface Register {
    router: typeof router
  }
}
