import { test, expect } from '@playwright/test';
import { loginAsAdminMobile } from './_helpers';
import { holdAnswers, mockGet } from './_queries';

test('mobile Activity retries a failed refresh without losing events or focus', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await loginAsAdminMobile(page);
  const event = { id: '1', action: 'vm.start', success: true, at: '2026-01-01T00:00:00Z' };
  const api = await mockGet(page, /\/api\/audit\?/, { events: [event], total: 51 });
  await page.goto('/m/activity');
  const feed = page.getByTestId('mobile-activity');
  const cards = feed.locator('.m-card-title');
  await expect(cards).toHaveText(['vm.start']);
  const refresh = feed.getByRole('button', { name: 'Refresh' });
  api.status = 503;
  await expect(refresh).toBeEnabled();
  await refresh.focus();
  await page.keyboard.press('Enter');
  await expect(feed.getByRole('alert')).toContainText('Showing the last known events');
  await expect(cards).toHaveText(['vm.start']);
  await expect(feed.getByRole('button', { name: 'Retry' })).toBeFocused();

  api.status = 200;
  api.json = { events: [{ ...event, id: '2', action: 'vm.stop' }, event], total: 52 };
  const release = holdAnswers(api);
  try {
    await page.keyboard.press('Enter');
    await expect(feed.getByRole('status')).toContainText('Refreshing');
    await expect(feed.getByRole('button', { name: /Retry|Refresh/ })).toBeDisabled();
    await expect(cards).toHaveText(['vm.start']);
  } finally {
    release();
  }
  await expect(cards).toHaveText(['vm.stop', 'vm.start']);
  await expect(feed.getByRole('status')).toHaveText('Most recent 2 of 52 events.');
  await expect(feed.getByRole('alert')).toHaveCount(0);
  await expect(refresh).toBeFocused();
});
