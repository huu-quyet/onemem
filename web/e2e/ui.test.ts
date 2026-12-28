import AxeBuilder from '@axe-core/playwright'
import { expect, test, type Page } from '@playwright/test'
import { randomUUID } from 'node:crypto'
import { baseURL } from './server'

type Event = Record<string, unknown>

// A user of this run alone, so the database may hold earlier runs.
const user = `reader-${randomUUID()}`

async function api(path: string, body: unknown, as = user) {
  const res = await fetch(`${baseURL}/v1/${path}`, {
    method: 'POST', body: JSON.stringify(body),
    headers: { 'Content-Type': 'application/json', Authorization: `Bearer ${process.env.UI_TEST_TOKEN}`, 'X-OneMem-User': as },
  })
  const text = await res.text()
  expect(res.ok, `${path}: ${res.status} ${text}`).toBe(true)
  return JSON.parse(text)
}

const event = (session: string, content: string, more: Event = {}): Event =>
  ({ schema_version: 1, event_id: randomUUID(), session_id: session, kind: 'turn', role: 'user', content, ...more })

const begun = new Set<unknown>()

async function store(events: Event[]) {
  const { session_id: session, agent_id } = events[0]
  if (!begun.has(session)) {
    begun.add(session)
    events = [{ schema_version: 1, event_id: randomUUID(), session_id: session, agent_id, kind: 'session_start', session: { source: 'startup' } }, ...events]
  }
  for (let i = 0; i < events.length; i += 100) {
    const receipt = await api('events', { events: events.slice(i, i + 100) })
    expect(receipt.rejected ?? []).toEqual([])
  }
}

async function open(page: Page, path: string, as = user) {
  await page.goto(path)
  await page.getByLabel(/^User/).fill(as)
  await page.getByLabel('Token', { exact: true }).fill(process.env.UI_TEST_TOKEN!)
  await page.getByRole('button', { name: 'Sign in' }).click()
  await expect(page.getByRole('navigation', { name: 'Main' })).toBeVisible()
}

const accessible = async (page: Page) =>
  expect((await new AxeBuilder({ page }).withTags(['wcag2a', 'wcag2aa', 'wcag21a', 'wcag21aa']).analyze()).violations).toEqual([])

let problems: string[]
// A user exists once something was asked or stored for them.
test.beforeAll(() => api('recall', { query: 'anything' }))
test.beforeEach(({ page }) => {
  problems = []
  page.on('pageerror', (e) => problems.push(e.message))
  // The browser reports what the content security policy blocked as an error too.
  page.on('console', (m) => { if (m.type() === 'error' && !/status of 40[13]/.test(m.text())) problems.push(m.text()) })
})
test.afterEach(() => expect(problems).toEqual([]))

test('signs in with a token that never stays in the browser', async ({ page, context }) => {
  await page.goto('/ui/')
  await accessible(page)
  await page.getByLabel('Token', { exact: true }).fill('wrong')
  await page.getByRole('button', { name: 'Sign in' }).click()
  await expect(page.getByRole('alert')).toBeVisible()
  await page.getByLabel(/^User/).fill(user)
  await page.getByLabel('Token', { exact: true }).fill(process.env.UI_TEST_TOKEN!)
  await page.getByRole('button', { name: 'Sign in' }).focus()
  await page.keyboard.press('Enter')
  await expect(page.getByRole('heading', { name: 'Overview' })).toBeVisible()

  const token = process.env.UI_TEST_TOKEN!
  const [cookie] = await context.cookies(`${baseURL}/ui/`)
  expect(cookie).toMatchObject({ httpOnly: true, sameSite: 'Strict', path: '/ui/' })
  expect(cookie.value).not.toContain(token)
  expect(await page.evaluate(() => JSON.stringify([{ ...localStorage }, { ...sessionStorage }, document.cookie]))).not.toContain(token)

  // The server forgets the session, as when a token is revoked: the page notices by itself.
  await context.clearCookies()
  await expect(page.getByRole('heading', { name: 'Sign in to OneMem' })).toBeVisible({ timeout: 15_000 })
  await open(page, '/ui/')

  await page.getByRole('button', { name: 'Sign out' }).click()
  await expect(page.getByLabel('Token', { exact: true })).toBeVisible()
})

test('goes from an agent to a session, a turn, its events and what was remembered', async ({ page }) => {
  const session = randomUUID()
  const word = `atlas${randomUUID().slice(0, 8)}`
  const agent = `agent-${randomUUID().slice(0, 8)}`
  const of = (turn: string) => ({ agent_id: agent, turn_id: turn, run_id: `${turn}-run` })
  await store([
    event(session, `Who owns ${word}?`, of('first')),
    { ...event(session, '', of('first')), kind: 'tool_call', role: undefined, content: undefined, tool: { call_id: 'c1', name: 'search', input: { q: word } } },
    { ...event(session, '', of('first')), kind: 'tool_result', role: undefined, content: 'timed out', tool: { call_id: 'c1', name: 'search', ok: false, error: 'timed out' } },
    { ...event(session, `Lan owns ${word}`, of('second')), kind: 'note', role: undefined },
    { ...event(session, `Keep ${word} on PostgreSQL`, of('second')), kind: 'decision', role: undefined, decision: { status: 'accepted', rationale: 'one database' } },
  ])
  await api('recall', { query: `who owns ${word}`, scope: { session_id: session }, turn_id: 'second' })

  await open(page, '/ui/')
  await page.getByRole('row', { name: agent }).getByRole('link').click()
  await page.getByRole('list', { name: 'Sessions' }).getByRole('link').click()
  const events = page.getByRole('region', { name: 'Events' })
  await expect(events.getByRole('listitem')).toHaveCount(6)
  await expect(events.getByText('timed out')).toBeVisible()
  await accessible(page)

  await page.getByRole('navigation', { name: 'Turns' }).getByRole('link', { name: /second/ }).click()
  await expect(events.getByRole('listitem')).toHaveCount(2)
  await page.getByRole('tab', { name: 'Facts' }).click()
  await expect(page.getByRole('tabpanel').getByText(`Lan owns ${word}`)).toBeVisible()
  await page.getByRole('tab', { name: 'Decisions' }).click()
  await expect(page.getByText('Why: one database')).toBeVisible()
  await page.getByRole('tab', { name: 'Recalled' }).click()
  await expect(page.getByRole('tabpanel').getByText(`Lan owns ${word}`)).toBeVisible()
  await accessible(page)

  // The address keeps the place.
  await page.reload()
  await expect(page.getByRole('tab', { name: 'Recalled' })).toHaveAttribute('aria-selected', 'true')

  await page.goto(`/ui/memory?q=${word}`)
  await expect(page.getByText(`Lan owns ${word}`)).toBeVisible()
  await accessible(page)
  await page.getByRole('button', { name: 'Sign out' }).click()
  await api('recall', { query: word }, 'somebody-else')
  await open(page, `/ui/memory?q=${word}`, 'somebody-else')
  await expect(page.getByText('Nothing matches.')).toBeVisible()
  await page.goto(`/ui/sessions/${session}`)
  await expect(page.getByRole('alert').first()).toContainText('session not found')
  problems = [] // the browser logs the 404

  await page.goto('/ui/memory')
  await page.getByRole('searchbox').fill('no such words at all')
  await page.keyboard.press('Enter')
  await expect(page.getByText('Nothing matches.')).toBeVisible()
})

test('shows the text of recalled facts of every stored kind, however many were recalled', async ({ page }) => {
  const session = randomUUID()
  const fact = `The ferry${randomUUID().slice(0, 8)} leaves at noon`
  await store([{ ...event(session, fact), kind: 'note', role: undefined }])
  await api('recall', { query: fact, scope: { session_id: session } })

  // Only extraction with a model stores a preference, and one answer rarely holds 200 items. So the
  // trace is rewritten: it names the stored fact as a preference, behind 200 forgotten ones and a habit.
  await page.route('**/ui/api/recalls?*', async (route) => {
    const response = await route.fetch()
    const body = await response.json()
    const [trace] = body.recalls
    const stored = trace.items.filter((i: { kind: string }) => i.kind === 'fact')
    const forgotten = Array.from({ length: 200 }, (_, n) => ({ id: randomUUID(), kind: 'event', rank: n + 1, score: 1, sources: ['fact_fts'] }))
    trace.items = [...forgotten, ...stored.map((i: object) => ({ ...i, kind: 'preference' })), { id: 'habit:tool_usage', kind: 'habit', rank: 202, score: 1 }]
    await route.fulfill({ response, json: body })
  })

  await open(page, `/ui/sessions/${session}`)
  await page.getByRole('tab', { name: 'Recalled' }).click()
  const recalled = page.getByRole('tabpanel')
  await expect(recalled.getByText(fact)).toBeVisible()
  await expect(recalled.getByText('No longer stored')).toHaveCount(200)
  await expect(recalled.getByText('Text not shown here')).toHaveCount(1)
})

test('shows stored markup as text', async ({ page }) => {
  const session = randomUUID()
  const attack = `<img src=x onerror="document.title='owned'"><script>document.title='owned'</script> [x](javascript:alert(1)) ${randomUUID()}`
  await store([event(session, attack), { ...event(session, attack), kind: 'note', role: undefined }])
  await open(page, `/ui/sessions/${session}`)
  await expect(page.getByText(attack).first()).toBeVisible()
  await page.goto(`/ui/memory?q=${attack.slice(-36)}`)
  await expect(page.getByText(attack)).toBeVisible()
  await expect(page).toHaveTitle('OneMem')
  await expect(page.locator('main img, main script, main a[href^="javascript"]')).toHaveCount(0)
})

test('scrolls 5,000 events with few of them in the page, and shows new ones', async ({ page }) => {
  test.slow()
  const session = randomUUID()
  await store(Array.from({ length: 5000 }, (_, i) => event(session, `message ${i}`)))
  await open(page, '/ui/')
  const started = Date.now()
  await page.goto(`/ui/sessions/${session}`)
  const events = page.getByRole('region', { name: 'Events' })
  await expect(events.getByText('message 0', { exact: true })).toBeVisible()
  expect(Date.now() - started).toBeLessThan(process.env.CI ? 4000 : 1500)

  await expect(async () => {
    await events.evaluate((box) => { box.scrollTop = box.scrollHeight })
    await expect(events.getByText('message 4999', { exact: true })).toBeVisible({ timeout: 200 })
  }).toPass({ timeout: 40_000, intervals: [50] })
  expect(await events.getByRole('listitem').count()).toBeLessThan(60)

  await store([event(session, 'one more')])
  await expect(page.getByText('5,002 events')).toBeVisible({ timeout: 15_000 })
})

test('works from the keyboard', async ({ page }) => {
  const session = randomUUID()
  await store([event(session, 'typed')])
  await open(page, '/ui/')
  await page.reload()
  await expect(page.getByRole('heading', { name: 'Overview' })).toBeVisible()
  await page.keyboard.press('Tab')
  await expect(page.getByRole('link', { name: 'Skip to content' })).toBeFocused()
  await page.goto(`/ui/sessions/${session}`)
  await page.getByRole('tab', { name: 'Events' }).focus()
  await page.keyboard.press('ArrowRight')
  await expect(page.getByRole('tab', { name: 'Recalled' })).toHaveAttribute('aria-selected', 'true')
})

for (const colorScheme of ['light', 'dark'] as const) {
  test(`has readable ${colorScheme} colours, also on a phone`, async ({ page }) => {
    await page.emulateMedia({ colorScheme })
    await page.setViewportSize({ width: 375, height: 800 })
    await open(page, '/ui/')
    await expect(page.getByRole('heading', { name: 'Agents' })).toBeVisible()
    await accessible(page)
    expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true)
  })
}
