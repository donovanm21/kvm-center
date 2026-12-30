import { test, expect } from '@playwright/test';
import { loginAsAdmin } from './_helpers';

test('inventory search keeps the parent and selection across detail pages', async ({ page }) => {
  await loginAsAdmin(page);
  const inventory = page.getByRole('region', { name: 'Inventory' });
  await inventory.getByRole('button', { name: 'Inventory', exact: true }).click();
  const search = inventory.getByRole('searchbox');
  const first = inventory.getByRole('button', { name: /^VMs on / }).first();
  await first.click();
  const guest = inventory.locator('a[href^="/vms/"]').first();
  const path = await guest.getAttribute('href');
  const host = await inventory.locator('a[href^="/hosts/"]').first().getAttribute('href');
  await first.click();
  await search.fill(decodeURIComponent(path!.split('/').pop()!).toUpperCase());
  await expect(inventory.locator('a')).toHaveCount(2);
  await guest.click();
  await expect(page).toHaveURL(url => url.pathname === path);
  await expect(guest).toHaveAttribute('aria-current', 'page');
  await inventory.locator('a[href^="/hosts/"]').click();
  await expect(page).toHaveURL(url => url.pathname === host);
  await search.fill('no-such-inventory-object');
  await expect(inventory.getByText('No matches')).toBeVisible();
  await search.clear();
  await expect(first).toHaveAttribute('aria-expanded', 'false');
});

test('inventory respects migration locks, duplicate reports and tag search', async ({ page }) => {
  const vm = { name: 'build', uuid: 'vm-1', host_id: 'node-a', state: 'running', tags: ['nightly'] };
  await page.route('**/api/hosts', route => route.fulfill({ json: [
    { id: 'node-a', status: 'online' }, { id: 'node-b', status: 'online' },
  ] }));
  await page.route('**/api/vms', route => route.fulfill({ json: [vm, { ...vm, host_id: 'node-b' }] }));
  await page.route('**/api/migrations', route => route.fulfill({ json: [
    { status: 'running', source_host: 'node-a', vm_name: 'build' },
  ] }));
  await loginAsAdmin(page);
  const inventory = page.getByRole('region', { name: 'Inventory' });
  await inventory.getByRole('button', { name: 'Inventory', exact: true }).click();
  await inventory.getByRole('searchbox').fill('NIGHTLY');
  await expect(inventory.getByText('build', { exact: true })).toHaveCount(1);
  await expect(inventory.getByText('node-b')).toHaveCount(0);
  await expect(inventory.locator('a[href^="/vms/"]')).toHaveCount(0);
  await expect(inventory.getByLabel('Migration in progress')).toBeVisible();
});

for (const permission of ['host.view', 'vm.view']) {
  test(`inventory stays hidden with only ${permission}`, async ({ page }) => {
    await page.route('**/api/auth/login', async route => {
      const response = await route.fetch();
      const data = await response.json();
      await route.fulfill({ response, json: { ...data, permissions: [permission] } });
    });
    await loginAsAdmin(page);
    await expect(page.getByRole('region', { name: 'Inventory' })).toHaveCount(0);
    await expect(page.locator('nav.sidebar a[href="/' + (permission === 'host.view' ? 'hosts' : 'vms') + '"]')).toBeVisible();
  });
}
