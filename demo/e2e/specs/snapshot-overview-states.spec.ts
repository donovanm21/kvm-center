import { test, expect } from '@playwright/test';
import { loginAsAdmin } from './_helpers';
import { holdAnswers, mockGet, refreshQueries } from './_queries';

// The overview may say that no VM has snapshots only when it knows the VMs (issue #139).

const UUID = '11111111-1111-4111-8111-111111111111';
const vm = { uuid: UUID, name: 'fixture-vm', host_id: 'fixture-a', state: 'stopped', cpu_count: 1, cpu_usage: 0,
  mem_total_mb: 1024, mem_usage_mb: 0, snapshot_count: 2, disks: [], networks: [], tags: [] };
const NONE = 'No VMs have snapshots yet.';
const UNAVAILABLE = 'VM inventory unavailable. Retry by refreshing the page.';
const MISSING = /This VM is not in the inventory/;

for (const path of ['/snapshots', `/snapshots/vm/${UUID}`]) {
  test(`${path}: failed, slow and empty inventory differ`, async ({ page }) => {
    await loginAsAdmin(page);
    const vms = await mockGet(page, '**/api/vms', []);
    vms.status = 503;
    await page.goto(path);
    await expect(page.getByText(UNAVAILABLE, { exact: true })).toBeVisible();
    await expect(page.getByText(NONE)).toHaveCount(0);
    await expect(page.getByText(MISSING)).toHaveCount(0);

    vms.status = 200;
    const release = holdAnswers(vms);
    try {
      await page.reload();
      await expect(page.getByText('Loading VM inventory…', { exact: true })).toBeVisible();
      await expect(page.getByText(NONE)).toHaveCount(0);
      await expect(page.getByText(MISSING)).toHaveCount(0);
    } finally { release(); }
    await expect(page.getByText(NONE)).toBeVisible();
    await expect(page.getByText(MISSING)).toHaveCount(path === '/snapshots' ? 0 : 1);
  });
}

test('a failed refresh keeps the list, and a filter without matches is not "none"', async ({ page }) => {
  await page.clock.install();
  await loginAsAdmin(page);
  const vms = await mockGet(page, '**/api/vms', [vm]);
  await page.goto('/snapshots');
  await expect(page.getByRole('link', { name: /fixture-vm/ })).toBeVisible();
  vms.status = 503;
  await refreshQueries(page);
  await expect(page.getByText('VM inventory: showing last known data; refresh failed.', { exact: true })).toBeVisible();
  await expect(page.getByRole('link', { name: /fixture-vm/ })).toBeVisible();
  await page.getByPlaceholder('Filter…').fill('nothing like it');
  await expect(page.getByText('No VMs match your filter.')).toBeVisible();
  await expect(page.getByText(NONE)).toHaveCount(0);
});
