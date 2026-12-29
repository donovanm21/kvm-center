import { test, expect, type Page } from '@playwright/test';
import { loginAsAdmin } from './_helpers';
import { holdAnswers, mockGet, refreshQueries } from './_queries';

// "No history" and zero totals are claims about loaded data (issue #134).

const record = { id: 'm1', vm_name: 'fixture-vm', source_host: 'fixture-a', dest_host: 'fixture-b', mode: 'live',
  status: 'complete', started_at: 1768478400, elapsed_sec: 5 };
const total = (page: Page) => page.locator('.panel', { hasText: 'Total migrations' });
const EMPTY = 'No migration history yet.';

test('a failed or slow history is neither empty nor zero', async ({ page }) => {
  await loginAsAdmin(page);
  const migrations = await mockGet(page, '**/api/migrations', []);
  migrations.status = 503;
  await page.goto('/migrations');
  await expect(page.getByText(/^Failed to load: /)).toBeVisible();
  await expect(total(page)).toContainText('—');
  await expect(page.getByText(EMPTY)).toHaveCount(0);

  migrations.status = 200;
  const release = holdAnswers(migrations);
  try {
    await page.reload();
    await expect(page.getByText('Loading migration history…')).toBeVisible();
    await expect(total(page)).toContainText('—');
    await expect(page.getByText(EMPTY)).toHaveCount(0);
  } finally { release(); }
  await expect(page.getByText(EMPTY)).toBeVisible();
  await expect(total(page)).toContainText('0 active');
});

test('a failed refresh keeps the last known history', async ({ page }) => {
  await page.clock.install();
  await loginAsAdmin(page);
  const migrations = await mockGet(page, '**/api/migrations', [record]);
  await page.goto('/migrations');
  await expect(page.getByRole('cell', { name: 'fixture-vm' })).toBeVisible();
  migrations.status = 503;
  await refreshQueries(page);
  await expect(page.getByText(/Showing the last known history\./)).toBeVisible();
  await expect(page.getByRole('cell', { name: 'fixture-vm' })).toBeVisible();
  migrations.status = 200;
  await refreshQueries(page);
  await expect(page.getByText(/last known history/)).toHaveCount(0);
});

test('events do not hide a failed history, and a reconnect reloads it', async ({ page }) => {
  // The page's event stream: a migration event every 50 ms, and a reconnect on demand.
  await page.addInitScript(() => {
    class Events extends EventTarget {
      static CLOSED = 2;
      readyState = 1;
      onopen?: () => void;
      onerror?: () => void;
      timer = setInterval(() => this.dispatchEvent(new Event('migration')), 50);
      constructor() {
        super();
        setTimeout(() => this.onopen?.(), 0);
        Object.assign(window, { reconnectEvents: () => { this.onerror?.(); this.onopen?.(); } });
      }
      close() { clearInterval(this.timer); }
    }
    Object.assign(window, { EventSource: Events });
  });
  await loginAsAdmin(page);
  const migrations = await mockGet(page, '**/api/migrations', [record]);
  migrations.status = 503;
  await page.goto('/migrations');
  const failed = page.getByText(/^Failed to load: /);
  await expect(failed).toBeVisible();
  let requests = 0;
  page.on('request', (r) => { if (r.url().endsWith('/api/migrations')) requests++; });
  for (let i = 0; i < 15; i++) {
    await page.waitForTimeout(100);
    expect(await failed.isVisible()).toBe(true);
  }
  expect(requests).toBe(0);

  migrations.status = 200;
  await page.evaluate(() => (window as unknown as { reconnectEvents: () => void }).reconnectEvents());
  await expect(page.getByRole('cell', { name: 'fixture-vm' })).toBeVisible();
  await expect(failed).toHaveCount(0);
});
