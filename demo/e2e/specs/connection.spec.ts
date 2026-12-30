import { test, expect } from '@playwright/test';
import { loginAsAdmin } from './_helpers';

const connected = { contentType: 'text/event-stream', body: ': connected\n\n' };

test('live updates go on after the server answered with an error', async ({ page }) => {
  let streams = 0, inventories = 0;
  await page.route('**/api/events', route => streams++ === 0
    ? route.fulfill({ status: 502, body: 'Synthetic proxy error while the server restarts' })
    : route.fulfill(connected));
  page.on('request', r => { if (r.url().endsWith('/api/hosts')) inventories++; });
  await loginAsAdmin(page);
  await expect(page.getByText('reconnecting…')).toBeVisible();
  await page.waitForLoadState('networkidle');
  const before = inventories;
  // What changed in the meantime is loaded as soon as the stream is back.
  await expect.poll(() => inventories, { timeout: 15_000 }).toBeGreaterThan(before);
  expect(streams).toBeGreaterThan(1);
});

test('a session that ended leads back to the login page', async ({ page, context }) => {
  let streams = 0;
  await page.route('**/api/events', route => streams++ === 0 ? route.fulfill(connected) : route.continue());
  await loginAsAdmin(page);
  await page.waitForLoadState('networkidle'); // every answer renews the cookie, also one that is still on its way
  await context.clearCookies();
  // The server has closed the stream; the browser asks for a new one, which is refused.
  await expect(page.locator('#login-username')).toBeVisible({ timeout: 20_000 });
});
