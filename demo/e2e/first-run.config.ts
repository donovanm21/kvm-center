import { defineConfig, devices } from '@playwright/test';

// The first start of a server without users. scripts/validate-first-run.py
// runs this, not the seeded suite: the test starts, stops and restarts its own
// server. Nothing that could record the generated password is kept.
export default defineConfig({
  testDir: './first-run',
  timeout: 90_000,
  expect: { timeout: 10_000 },
  retries: 0,
  workers: 1,
  reporter: [['list']],
  use: { ignoreHTTPSErrors: true, video: 'off', trace: 'off', screenshot: 'off', actionTimeout: 15_000, navigationTimeout: 20_000 },
  projects: [{ name: 'first-run', use: { ...devices['Desktop Chrome'], viewport: { width: 1440, height: 900 } } }],
});
