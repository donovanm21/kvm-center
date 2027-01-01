import { test, expect } from '@playwright/test';
import { loginAsAdminMobile } from './_helpers';
import { holdAnswers, mockGet } from './_queries';

test('Overview refreshes all sources and keeps focus through a partial outage', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await loginAsAdminMobile(page);
  const hosts = await mockGet(page, '**/api/hosts', [{ status: 'online' }]);
  const vms = await mockGet(page, '**/api/vms', []);
  const migrations = await mockGet(page, '**/api/migrations', []);
  await page.goto('/m');
  const overview = page.getByTestId('mobile-dashboard');
  const counts = overview.locator('.m-stat-value');
  await expect(counts).toHaveText(['1/1', '0/0', '0', '0']);
  const refresh = overview.getByRole('button', { name: 'Refresh' });
  await expect(refresh).toBeEnabled();
  hosts.status = 503;
  vms.json = [{ uuid: '1', state: 'running' }];
  migrations.json = [{ id: '1', vm_name: 'guest', status: 'running' }];
  await refresh.focus();
  await page.keyboard.press('Enter');
  await expect(overview.getByRole('button', { name: 'Retry' })).toBeFocused();
  await expect(overview.getByText('last known; refresh failed')).toBeVisible();
  await expect(counts).toHaveText(['1/1', '1/1', '1', '1']);

  hosts.status = 200;
  hosts.json = [{ status: 'offline' }];
  const release = holdAnswers(hosts);
  try {
    await page.keyboard.press('Enter');
    await expect(overview.getByRole('status')).toHaveText('Refreshing…');
    await expect(overview.getByRole('button', { name: /Retry|Refresh/ })).toBeDisabled();
    await expect(counts).toHaveText(['1/1', '1/1', '1', '1']);
  } finally {
    release();
  }
  await expect(counts).toHaveText(['0/1', '1/1', '1', '1']);
  await expect(overview.getByText('last known; refresh failed')).toHaveCount(0);
  await expect(refresh).toBeFocused();
});

test('Overview retries missing inventory without reloading the page', async ({ page }) => {
  await loginAsAdminMobile(page);
  const sources = [
    await mockGet(page, '**/api/hosts', []),
    await mockGet(page, '**/api/vms', []),
    await mockGet(page, '**/api/migrations', []),
  ];
  for (const source of sources) source.status = 503;
  await page.goto('/m');
  const overview = page.getByTestId('mobile-dashboard');
  const counts = overview.locator('.m-stat-value');
  await expect(overview.getByText('unavailable', { exact: true })).toHaveCount(4);
  await expect(counts).toHaveText(['—', '—', '—', '—']);
  await expect(overview.getByText('No migrations yet.')).toHaveCount(0);

  for (const source of sources) source.status = 200;
  await overview.getByRole('button', { name: 'Retry' }).click();
  await expect(counts).toHaveText(['0/0', '0/0', '0', '0']);
  await expect(overview.getByText('No migrations yet.')).toBeVisible();
  await expect(overview.getByRole('button', { name: 'Refresh' })).toBeEnabled();
});
