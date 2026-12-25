import { execFileSync, spawn } from 'node:child_process'
import { randomBytes } from 'node:crypto'
import { mkdtempSync, rmSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'

const port = 18999
export const baseURL = `http://127.0.0.1:${port}`

/** Starts the real binary on the database of ONEMEM_TEST_PG_DSN, with a token that lives as long as the run. */
export default async function start() {
  const binary = process.env.ONEMEM_BIN
  const dsn = process.env.ONEMEM_TEST_PG_DSN
  if (!binary || !dsn) throw new Error('set ONEMEM_BIN, built with the tag ui, and ONEMEM_TEST_PG_DSN')
  const dir = mkdtempSync(join(tmpdir(), 'onemem-ui-'))
  process.env.UI_TEST_TOKEN = randomBytes(32).toString('hex')
  const inherited = Object.entries(process.env).filter(([name]) => !name.toUpperCase().startsWith('ONEMEM_'))
  const env = {
    ...Object.fromEntries(inherited),
    ONEMEM_AUTH_MODE: 'embedded',
    ONEMEM_EMBEDDED_TOKEN: process.env.UI_TEST_TOKEN,
    ONEMEM_DB_URL: dsn,
    ONEMEM_DATA_DIR: dir,
    ONEMEM_CACHE_DIR: join(dir, 'cache'),
    ONEMEM_RATE_LIMIT_ENABLED: 'false',
  }
  execFileSync(binary, ['migrate'], { env, stdio: 'pipe' })
  const hub = spawn(binary, ['serve', '--listen', `127.0.0.1:${port}`], { env, stdio: 'ignore' })
  const exited = new Promise((resolve) => hub.once('exit', resolve))
  const stop = async () => {
    hub.kill()
    await exited
    rmSync(dir, { recursive: true, force: true, maxRetries: 10 })
  }
  for (let i = 0; i < 150; i++) {
    if (await fetch(`${baseURL}/readyz`).then((r) => r.ok, () => false)) return stop
    await new Promise((resolve) => setTimeout(resolve, 100))
  }
  await stop()
  throw new Error('onemem serve did not become ready')
}
