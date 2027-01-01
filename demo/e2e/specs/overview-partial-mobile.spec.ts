import { test, expect } from '@playwright/test';
import { loginAsAdminMobile } from './_helpers';
import { mockGet, refreshQueries } from './_queries';

// Only the failed source should stay stale. Both VM tiles use the same answer.
for (const { resource, expected, staleTiles } of [
  { resource: 'hosts', expected: ['1/1', '0/2', '0', '2'], staleTiles: [0] },
  { resource: 'vms', expected: ['0/1', '1/1', '0', '1'], staleTiles: [1, 3] },
  { resource: 'migrations', expected: ['0/1', '0/2', '1', '2'], staleTiles: [2] },
] as const) {
  test(`Overview isolates an outage of ${resource} and recovers on reconnect`, async ({ page }) => {
    await page.clock.install();
    await loginAsAdminMobile(page);
    const migration = { id: '1', vm_name: 'before', status: 'running', source_host: 'a', dest_host: 'b' };
    const endpoints = {
      hosts: await mockGet(page, '**/api/hosts', [{ status: 'online' }]),
      vms: await mockGet(page, '**/api/vms', [{ uuid: '1', state: 'running' }]),
      migrations: await mockGet(page, '**/api/migrations', [migration]),
    };
    await page.goto('/m');
    const overview = page.getByTestId('mobile-dashboard');
    const counts = overview.locator('.m-stat-value');
    await expect(counts).toHaveText(['1/1', '1/1', '1', '1']);
    await expect(overview.locator('.m-card-title')).toHaveText('before');

    endpoints[resource].status = 503;
    endpoints.hosts.json = [{ status: 'offline' }];
    endpoints.vms.json = [{ uuid: '1', state: 'stopped' }, { uuid: '2', state: 'paused' }];
    endpoints.migrations.json = [{ ...migration, vm_name: 'after', status: 'complete' }];
    await refreshQueries(page);
    const stale = overview.getByText('last known; refresh failed', { exact: true });
    await expect(stale).toHaveCount(staleTiles.length);
    for (const tile of staleTiles) {
      await expect(overview.locator('.m-stat').nth(tile)).toContainText('last known; refresh failed');
    }
    await expect(counts).toHaveText([...expected]);
    await expect(overview.locator('.m-card-title')).toHaveText(resource === 'migrations' ? 'before' : 'after');
    await expect(overview.locator('.m-error')).toHaveCount(resource === 'migrations' ? 1 : 0);

    endpoints[resource].status = 200;
    await refreshQueries(page);
    await expect(counts).toHaveText(['0/1', '0/2', '0', '2']);
    await expect(stale).toHaveCount(0);
    await expect(overview.locator('.m-error')).toHaveCount(0);
    await expect(overview.locator('.m-card-title')).toHaveText('after');
  });
}
