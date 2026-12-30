import { test, expect } from '@playwright/test';
import { loginAsAdmin } from './_helpers';
import { mockGet, refreshQueries } from './_queries';

// Only VMs that are eligible at that moment are queued for a kvm-tools update,
// whatever was selected before (issue #135). The request is intercepted.

const vm = (n: number, version = 'v1') => ({ uuid: `${n}1111111-1111-4111-8111-111111111111`, name: `vm-${n}`, host_id: 'fixture-a',
  state: 'running', guest_agent: true, kvm_tools_version: version, cpu_count: 1, cpu_usage: 0, mem_total_mb: 1024, mem_usage_mb: 0,
  disks: [], networks: [], tags: [] });
const migrating = { id: 'm1', vm_name: 'vm-3', source_host: 'fixture-a', dest_host: 'fixture-b', mode: 'live', status: 'running', started_at: 1768478400 };

test('VMs that became current, locked or absent are left out of the update', async ({ page }) => {
  await page.clock.install();
  await loginAsAdmin(page);
  const vms = await mockGet(page, '**/api/vms', [1, 2, 3, 4].map(n => vm(n)));
  const migrations = await mockGet(page, '**/api/migrations', []);
  await mockGet(page, '**/api/kvm-tools/version', { version: 'v2' });
  const queued: { uuids: string[] }[] = [];
  await page.route('**/api/kvm-tools/update', async route => {
    queued.push(route.request().postDataJSON());
    await route.fulfill({ json: { status: 'queued', count: 1 } });
  });
  await page.goto('/kvm-tools');
  await page.getByRole('checkbox', { name: 'Select all updateable' }).check();
  await expect(page.getByRole('button', { name: 'Update 4 selected' })).toBeEnabled();

  vms.json = [vm(1), vm(2, 'v2'), vm(3)]; // 2 is current, 4 is gone
  migrations.json = [migrating];          // 3 is locked
  await refreshQueries(page);
  await expect(page.getByText(/^3 selected VMs left out: up to date, migrating or gone\./)).toBeVisible();
  await page.getByRole('button', { name: 'Update 1 selected' }).click();
  await expect.poll(() => queued.length).toBe(1);
  expect(queued[0].uuids).toEqual([vm(1).uuid]);

  // Nothing eligible is left, so there is nothing to submit.
  await expect(page.getByRole('button', { name: 'Update 0 selected' })).toBeDisabled();
  await page.getByRole('button', { name: 'Deselect' }).click();
  await expect(page.getByText(/left out/)).toHaveCount(0);
});

test('without the latest version, no VM is called current', async ({ page }) => {
  await loginAsAdmin(page);
  await mockGet(page, '**/api/vms', [vm(1), vm(2, 'v2')]);
  await mockGet(page, '**/api/migrations', []);
  const latest = await mockGet(page, '**/api/kvm-tools/version', { version: 'v2' });
  latest.status = 503;
  await page.goto('/kvm-tools');
  await expect(page.getByText('UNKNOWN', { exact: true })).toHaveCount(2);
  await expect(page.getByText(/^Reporting v1 — the version the server ships is not known/)).toBeVisible();
  await expect(page.getByRole('button', { name: 'Current (0)' })).toBeVisible();
  await expect(page.getByRole('checkbox', { name: 'Select vm-1' })).toBeDisabled();
  await page.getByRole('button', { name: /^Warnings/ }).click();
  await expect(page.getByText('No VMs match this filter.')).toBeVisible();
});

test('the selection survives a filter, and unloaded VMs are not "up to date"', async ({ page }) => {
  await loginAsAdmin(page);
  const vms = await mockGet(page, '**/api/vms', [vm(1), vm(2, 'v2')]);
  await mockGet(page, '**/api/migrations', []);
  await mockGet(page, '**/api/kvm-tools/version', { version: 'v2' });
  await page.goto('/kvm-tools');
  await page.getByRole('checkbox', { name: 'Select vm-1' }).check();
  await page.getByRole('button', { name: /^Current/ }).click();
  await expect(page.getByRole('checkbox', { name: 'Select vm-1' })).toHaveCount(0);
  await expect(page.getByRole('button', { name: 'Update 1 selected' })).toBeEnabled();

  vms.status = 503;
  await page.reload();
  await expect(page.getByText('VM inventory unavailable. Retry by refreshing the page.', { exact: true })).toBeVisible();
  await page.getByRole('button', { name: /^Warnings/ }).click();
  await expect(page.getByText(/All guests on the latest|No VMs match/)).toHaveCount(0);
});

test('an update can be queued over plain HTTP', async ({ page }) => {
  // Browsers have no crypto.randomUUID there.
  await page.addInitScript(() => Object.defineProperty(Crypto.prototype, 'randomUUID', { value: undefined }));
  await loginAsAdmin(page);
  await mockGet(page, '**/api/vms', [vm(1)]);
  await mockGet(page, '**/api/migrations', []);
  await mockGet(page, '**/api/kvm-tools/version', { version: 'v2' });
  const queued: { request_id: string; uuids: string[] }[] = [];
  await page.route('**/api/kvm-tools/update', async route => {
    queued.push(route.request().postDataJSON());
    await route.fulfill({ json: { status: 'queued', count: 1 } });
  });
  await page.goto('/kvm-tools');
  await page.getByRole('checkbox', { name: 'Select vm-1' }).check();
  await page.getByRole('button', { name: 'Update 1 selected' }).click();
  await expect(page.getByText(/^Retained 1 update request;/)).toBeVisible();
  expect(queued).toEqual([{ request_id: expect.stringMatching(/^[0-9a-f]{32}$/), uuids: [vm(1).uuid] }]);
});

test('a guest that the server cannot update says what to do and is not queued', async ({ page }) => {
  await loginAsAdmin(page);
  await mockGet(page, '**/api/vms', [vm(1), { ...vm(2), kvm_tools_update_by_hand: true }]);
  await mockGet(page, '**/api/migrations', []);
  await mockGet(page, '**/api/kvm-tools/version', { version: 'v2' });
  await page.goto('/kvm-tools');
  await expect(page.getByText('Reporting v1 — the server cannot update this installation; run the installer in the guest (server ships v2)')).toBeVisible();
  await expect(page.getByText('OUTDATED', { exact: true })).toHaveCount(2);
  await expect(page.getByRole('checkbox', { name: 'Select vm-2' })).toBeDisabled();
  await page.getByRole('checkbox', { name: 'Select all updateable' }).check();
  await expect(page.getByRole('button', { name: 'Update 1 selected' })).toBeEnabled();
});

test('VMs are sorted by the numbers of their kvm-tools version', async ({ page }) => {
  await loginAsAdmin(page);
  await mockGet(page, '**/api/vms', [vm(1, 'v5.60.13'), vm(2, 'v5.60.9'), vm(3, 'v5.9.20')]);
  await mockGet(page, '**/api/migrations', []);
  await mockGet(page, '**/api/kvm-tools/version', { version: 'v5.61.0' });
  await page.goto('/kvm-tools');
  await page.getByRole('button', { name: 'Reported version' }).click();
  await expect(page.locator('tbody tr td:nth-child(5)')).toHaveText(['v5.9.20', 'v5.60.9', 'v5.60.13']);
});
