import { test, expect } from '@playwright/test';
import { loginAsAdmin } from './_helpers';
import { holdAnswers, mockGet, refreshQueries } from './_queries';

// The Metrics and Notifications forms must report a failed load instead of
// loading forever, and keep unsaved edits (issue #136).

for (const tab of [
  { path: '/settings/metrics', api: '**/api/settings/metrics', save: 'Save settings', field: 'https://influx.example.com:8086',
    json: { enabled: false, url: 'https://influx.fixture' } },
  { path: '/settings/notifications', api: '**/api/settings/notifications', save: 'Save settings', field: 'smtp.example.com',
    json: { config: { channels: [], event_types: {}, smtp_host: 'smtp.fixture' }, all_types: ['host.offline'] } },
]) {
  test(`${tab.path} reports a failed load and recovers`, async ({ page }) => {
    await loginAsAdmin(page);
    const settings = await mockGet(page, tab.api, tab.json);
    settings.status = 503;
    await page.goto(tab.path);
    await expect(page.getByText(/^Failed to load: .* Refresh the page to retry\.$/)).toBeVisible();
    await expect(page.getByRole('button', { name: tab.save })).toHaveCount(0);

    settings.status = 200;
    const release = holdAnswers(settings);
    try {
      await page.reload();
      await expect(page.getByText('Loading…', { exact: true })).toBeVisible();
      await expect(page.getByRole('button', { name: tab.save })).toHaveCount(0);
    } finally { release(); }
    await expect(page.getByRole('button', { name: tab.save })).toBeVisible();
    await expect(page.getByText(/^Failed to load/)).toHaveCount(0);
  });

  test(`${tab.path} keeps unsaved edits when a refresh fails`, async ({ page }) => {
    await page.clock.install();
    await loginAsAdmin(page);
    const settings = await mockGet(page, tab.api, tab.json);
    await page.goto(tab.path);
    const field = page.getByPlaceholder(tab.field, { exact: true });
    await field.fill('unsaved.fixture');
    settings.status = 503;
    await refreshQueries(page);
    await expect(page.getByText(/^Could not refresh these settings/)).toBeVisible();
    await expect(field).toHaveValue('unsaved.fixture');
    settings.status = 200;
    await refreshQueries(page);
    await expect(page.getByText(/^Could not refresh these settings/)).toHaveCount(0);
    await expect(field).toHaveValue('unsaved.fixture');
  });
}

test('the log shipping panel reports a failed load instead of disappearing', async ({ page }) => {
  await loginAsAdmin(page);
  const shipping = await mockGet(page, '**/api/settings/audit-shipping', { enabled: false });
  shipping.status = 503;
  await page.goto('/settings/audit');
  const panel = page.locator('.panel', { hasText: 'External log shipping' });
  await expect(panel.getByText(/^Failed to load: /)).toBeVisible();
  await expect(panel.getByRole('checkbox')).toHaveCount(0);
  shipping.status = 200;
  const release = holdAnswers(shipping);
  try {
    await page.reload();
    await expect(panel.getByText('Loading…', { exact: true })).toBeVisible();
  } finally { release(); }
  await expect(panel.getByRole('checkbox', { name: 'Enable shipping' })).toBeVisible();
});

test('the Discord Gateway panel reports a failed load and recovers by itself', async ({ page }) => {
  await loginAsAdmin(page);
  await mockGet(page, '**/api/settings/notifications', { config: { channels: [], event_types: {} }, all_types: [] });
  const gateway = await mockGet(page, '**/api/settings/discord-gateway', { enabled: false, status: 'disabled' });
  gateway.status = 503;
  await page.goto('/settings/notifications');
  await expect(page.getByText(/^Discord Gateway settings failed to load: /)).toBeVisible();
  gateway.status = 200;
  await expect(page.getByText(/^Discord Gateway settings failed to load: /)).toHaveCount(0);
});
