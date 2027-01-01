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

test('inventory reveals the selected VM and switches task scope without carrying filters', async ({ page }) => {
  await loginAsAdmin(page);
  const [vm] = await (await page.request.get('/api/vms')).json();
  const selected = { ...vm, name: 'Zebra' };
  const peer = { ...vm, uuid: 'peer-vm', name: 'Comparison VM' };
  const others = Array.from({ length: 40 }, (_, i) => ({ ...vm, uuid: 'extra-' + i, name: 'Build ' + i }));
  await page.route('**/api/vms', route => route.fulfill({ json: [selected, ...others, peer] }));
  await page.route('**/api/migrations', route => route.fulfill({ json: [] }));
  const start = '/vms/' + encodeURIComponent(vm.uuid) + '/tasks';
  await page.goto(start);
  const panel = page.getByRole('region', { name: 'Task history' });
  await panel.getByRole('searchbox').fill('original-filter');
  const nav = page.getByRole('region', { name: 'Inventory' });
  await nav.getByRole('button', { name: 'Inventory', exact: true }).click();
  const parent = nav.getByRole('button', { name: 'VMs on ' + vm.host_id, exact: true });
  await expect(parent).toHaveAttribute('aria-expanded', 'true');
  await expect(nav.locator('a[aria-current]')).toHaveAttribute('href', start);
  await expect(nav.locator('a[aria-current]')).toBeInViewport();
  await parent.click();
  await expect(parent).toHaveAttribute('aria-expanded', 'false');
  await parent.click();
  const next = nav.getByRole('link', { name: /Comparison VM/ });
  await expect(next).toHaveAttribute('href', '/vms/peer-vm/tasks');
  const details = page.waitForResponse(r => new URL(r.url()).pathname === '/api/tasks/recent'
    && new URL(r.url()).searchParams.get('vm_uuid') === peer.uuid);
  await next.press('Enter');
  expect((await details).status()).toBe(200);
  await expect(panel.getByRole('searchbox')).toHaveValue('');
  await expect(nav.locator('a[aria-current]')).toHaveText(peer.name);
  await expect(nav.locator('a[href^="/hosts/"]').filter({ hasText: vm.host_id })).toHaveAttribute(
    'href', '/hosts/' + encodeURIComponent(vm.host_id));
  await page.goBack();
  await expect(panel.getByRole('searchbox')).toHaveValue('original-filter');
  await expect(nav.locator('a[aria-current]')).toHaveAttribute('href', start);
});

test('inventory keeps host tabs, drops alarm selection and ignores unavailable tabs', async ({ page }) => {
  await loginAsAdmin(page);
  const [host] = await (await page.request.get('/api/hosts')).json();
  const peer = { ...host, id: 'second node' };
  await page.route('**/api/hosts', route => route.fulfill({ json: [host, peer] }));
  const nav = page.getByRole('region', { name: 'Inventory' });
  const open = nav.getByRole('button', { name: 'Inventory', exact: true });
  const link = nav.getByRole('link', { name: /second node/ });
  const base = '/hosts/' + encodeURIComponent(host.id);
  await page.goto(base + '/alarms?occurrence=first');
  await open.click();
  await expect(link).toHaveAttribute('href', '/hosts/second%20node/alarms');
  await link.click();
  await expect(page).toHaveURL(url => url.pathname === '/hosts/second%20node/alarms' && !url.search);
  await expect(page.getByRole('region', { name: 'Alarm history' })).toBeVisible();
  await page.goto(base + '/storage');
  await open.click();
  await expect(link).toHaveAttribute('href', '/hosts/second%20node/storage');
  await page.goto(base + '/unknown');
  await open.click();
  await expect(link).toHaveAttribute('href', '/hosts/second%20node');
  await page.route('**/api/auth/me', async route => {
    const response = await route.fetch();
    await route.fulfill({ response, json: { ...await response.json(), permissions: ['host.view', 'vm.view'] } });
  });
  await page.goto(base + '/alarms');
  await open.click();
  await expect(page.getByText('Alarm history requires alarm.view permission.')).toBeVisible();
  await expect(link).toHaveAttribute('href', '/hosts/second%20node');
});

test('Tab skips the closed drawer and reaches Inventory when navigation is visible', async ({ page }) => {
  await loginAsAdmin(page);
  const lastButton = page.locator('header.topbar button').last();
  const inventory = page.getByRole('button', { name: 'Inventory', exact: true });
  const toggle = page.getByRole('button', { name: 'Toggle navigation' });
  await page.setViewportSize({ width: 1024, height: 768 });
  await lastButton.press('Tab');
  await expect(page.locator('nav.sidebar :focus')).toHaveCount(0);
  await expect(page.locator(':focus')).toBeInViewport();

  await toggle.press('Enter');
  await expect(inventory).toBeInViewport();
  await lastButton.press('Tab');
  await expect(inventory).toBeFocused();
  await toggle.press('Enter');
  await expect(inventory).toBeHidden();

  await page.setViewportSize({ width: 1025, height: 768 });
  await lastButton.press('Tab');
  await expect(inventory).toBeFocused();
  await expect(inventory).toBeInViewport();
});

for (const kind of ['hosts', 'vms']) {
  test(`keyboard can skip from selected ${kind} row to main content`, async ({ page }) => {
    await page.clock.install();
    await loginAsAdmin(page);
    const inventory = page.getByRole('region', { name: 'Inventory' });
    await inventory.getByRole('button', { name: 'Inventory', exact: true }).press('Enter');
    if (kind === 'vms') await inventory.getByRole('button', { name: /^VMs on / }).first().press('Space');
    const row = inventory.locator(`a[href^="/${kind}/"]`).first();
    await row.press('Enter');
    await expect(row).toHaveAttribute('aria-current', 'page');
    await expect(row).toBeFocused();
    await page.keyboard.press('Tab');
    const skip = inventory.getByRole('button', { name: 'Skip to selected object' });
    await expect(skip).toBeFocused();
    await Promise.all([page.waitForResponse(`**/api/${kind}`), page.clock.fastForward(61_000)]);
    await expect(skip).toBeFocused();
    await expect(skip).toBeInViewport({ ratio: 0.95 });
    await page.keyboard.press('Shift+Tab');
    await expect(row).toBeFocused();
    await page.keyboard.press('Tab');
    await page.keyboard.press('Enter');
    await expect(page.getByRole('main')).toBeFocused();
    await expect(page.getByRole('main').getByRole('link', { name: 'Summary', exact: true })).toBeVisible();
    await page.keyboard.press('Tab');
    await expect(page.locator('main :focus')).toBeVisible();
  });
}
