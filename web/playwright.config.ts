import { defineConfig, devices } from '@playwright/test'
import { baseURL } from './e2e/server'

export default defineConfig({
  testDir: 'e2e',
  globalSetup: './e2e/server.ts',
  forbidOnly: !!process.env.CI,
  // One server and one user behind every test.
  workers: 1,
  timeout: 60_000,
  use: { baseURL, trace: 'retain-on-failure', ...devices['Desktop Chrome'] },
})
