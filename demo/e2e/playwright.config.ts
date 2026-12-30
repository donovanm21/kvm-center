import { defineConfig, devices } from '@playwright/test';

// Playwright Tier 2 config: assertion-driven SPA tests.
//
// Differences from demo/walkthroughs/playwright.config.ts:
//   - No video by default (only on first retry).
//   - Trace on first retry so a failing CI run gives us a debug
//     timeline without bloating successful runs.
//   - Tighter per-test timeout (45 s vs 90 s) because these are
//     assertion-driven, not slow-paced demo recordings.
//   - Two retries — flaky-test guard for the noisy demo backend.

export default defineConfig({
  testDir: './specs',
  timeout: 45_000,
  expect: { timeout: 8_000 },
  retries: 2,
  workers: 1, // shared demo backend; one test at a time keeps state clean
  reporter: [['list']],
  outputDir: './output',
  use: {
    baseURL: process.env.KVMC_DEMO_URL ?? 'https://localhost:8290',
    ignoreHTTPSErrors: true,
    video: 'retain-on-failure',
    trace: 'retain-on-failure',
    screenshot: 'only-on-failure',
    // 25 s gives the demo seed + first telemetry tick + page render headroom
    // on a cold runner. The previous 12 s flaked deterministically on
    // first-of-day runs (inventory-table waitFor).
    actionTimeout: 25_000,
    navigationTimeout: 25_000,
  },
  projects: [
    {
      name: 'chromium',
      testIgnore: /mobile\.spec\.ts/,
      use: {
        ...devices['Desktop Chrome'],
        viewport: { width: 1440, height: 900 },
      },
    },
    // v5.46.0: iPhone profile for the mobile /m route tree. Same
    // backend, same fixtures — just a phone-shaped viewport with
    // mobile UA so MobileShell renders. Only runs the mobile spec
    // file; the desktop project ignores it.
    {
      name: 'iphone',
      testMatch: /mobile\.spec\.ts/,
      use: {
        ...devices['iPhone 15'],
        // WebKit of Playwright 1.66 on Linux waits forever when a server asks
        // for a client certificate, as ours does (agents have one, browsers
        // don't have to). With this option Playwright makes the TLS
        // connections itself; the address is never visited, so no
        // certificate is sent.
        clientCertificates: [{ origin: 'https://unused.invalid', passphrase: 'unused' }],
      },
    },
  ],
});
