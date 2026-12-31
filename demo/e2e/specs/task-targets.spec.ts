import type { Page } from '@playwright/test';
import { expect, test } from './_test';
import { loginAsAdmin } from './_helpers';
import { mockGet, refreshQueries } from './_queries';

async function checkDestination(page: Page, name: string) {
  // The URL can change while the previous object's breadcrumb is still visible.
  const currentCrumb = page.locator('.object-path [aria-current]');
  await expect(currentCrumb).toHaveText(name);
  await expect(currentCrumb).toBeVisible();
  await expect(page.locator('main:focus-within')).toHaveCount(1);
  await page.keyboard.press('Tab');
  await expect(page.locator('main :focus')).toHaveCount(1);
}

const task = {
  request_id: 'before-move', action: 'MIGRATE', host_id: 'Rack #2', vm_name: 'ledger',
  vm_uuid: 'AA-01', submitted_at: '2026-01-02T03:04:05Z', outcome: 'failed',
};
const current = { uuid: 'aa-01', name: 'accounts', host_id: 'new-host' };
const hosts = [{ id: task.host_id }, { id: current.host_id }];

test('task history links by UUID after a rename and move and preserves the recorded host', async ({ page }) => {
  await loginAsAdmin(page);
  const [vm] = await (await page.request.get('/api/vms')).json();
  await mockGet(page, '**/api/vms', [
    { ...vm, name: task.vm_name, uuid: 'reused-name' }, { ...vm, ...current },
    { ...vm, ...current, host_id: task.host_id, name: 'stale-copy' },
  ]);
  await mockGet(page, '**/api/hosts', hosts);
  await mockGet(page, '**/api/tasks/recent?*', { entries: [task] });
  await page.goto('/hosts/Rack%20%232/tasks');
  const history = page.getByRole('region', { name: 'Task history' });
  const row = history.locator('tbody tr');
  await expect(row).toContainText('ledger on Rack #2');
  await expect(row.getByRole('link', { name: 'ledger' })).toHaveAttribute('href', '/vms/aa-01');
  await expect(row.getByRole('link', { name: 'Rack #2' })).toHaveAttribute('href', '/hosts/Rack%20%232');
  await history.getByRole('searchbox').fill('aa-01');
  await row.getByRole('button', { name: 'MIGRATE' }).click();
  const dialog = page.getByRole('dialog');
  await expect(dialog).toContainText('ledger on Rack #2');
  await expect(dialog.getByRole('link', { name: 'new-host' })).toHaveAttribute('href', '/hosts/new-host');
  await dialog.getByRole('link', { name: 'accounts' }).press('Enter');
  await expect(dialog).toHaveCount(0);
  await expect(page).toHaveURL(/\/vms\/aa-01$/);
  await checkDestination(page, current.name);
});

test('recent task links navigate without opening details and dismiss the pane from details', async ({ page }) => {
  await loginAsAdmin(page);
  const [vm] = await (await page.request.get('/api/vms')).json();
  await mockGet(page, '**/api/tasks/recent?*', { entries: [
    { ...task, vm_uuid: vm.uuid, vm_name: vm.name, host_id: vm.host_id },
    { request_id: 'host-job', host_id: vm.host_id, action: 'UPDATE', submitted_at: task.submitted_at, outcome: 'success' },
  ] });
  await page.goto('/');
  const header = page.getByRole('button', { name: /^Recent Tasks/ });
  await header.click();
  const pane = page.locator('.recent-tasks');
  await pane.getByRole('link', { name: vm.name, exact: true }).press('Enter');
  await expect(page).toHaveURL(url => url.pathname === '/vms/' + encodeURIComponent(vm.uuid));
  await expect(page.getByRole('dialog')).toHaveCount(0);
  await expect(header).toHaveAttribute('aria-expanded', 'false');
  await checkDestination(page, vm.name);
  await header.press('Enter');
  const update = pane.getByRole('button', { name: 'UPDATE' });
  await update.press('Enter');
  const hostLink = page.getByRole('dialog').getByRole('link', { name: vm.host_id });
  const newTab = page.context().waitForEvent('page');
  await hostLink.click({ modifiers: ['ControlOrMeta'] });
  const opened = await newTab;
  await expect(opened).toHaveURL(url => url.pathname === '/hosts/' + encodeURIComponent(vm.host_id));
  await opened.close();
  await expect(hostLink).toBeVisible();
  await expect(header).toHaveAttribute('aria-expanded', 'true');
  await page.keyboard.press('Escape');
  await expect(update).toBeFocused();
  await update.click();
  await hostLink.click();
  await expect(page).toHaveURL(url => url.pathname === '/hosts/' + encodeURIComponent(vm.host_id));
  await expect(page.getByRole('dialog')).toHaveCount(0);
  await expect(header).toHaveAttribute('aria-expanded', 'false');
  await checkDestination(page, vm.host_id);
});

test('task links disappear when inventory fails and never guess by name', async ({ page }) => {
  await page.clock.install();
  await loginAsAdmin(page);
  const vms = await mockGet(page, '**/api/vms', [current, { ...current, name: task.vm_name, uuid: 'different' }]);
  await mockGet(page, '**/api/hosts', hosts);
  await mockGet(page, '**/api/tasks/recent?*', { entries: [
    task, { ...task, vm_uuid: undefined, request_id: 'legacy' }, { ...task, vm_uuid: 'gone', request_id: 'deleted' },
  ] });
  await page.goto('/hosts/Rack%20%232/tasks');
  const panel = page.getByRole('region', { name: 'Task history' });
  const links = panel.locator('a[href^="/vms/"]');
  await expect(links).toHaveCount(1);
  await expect(links).toHaveAttribute('href', '/vms/aa-01');
  vms.status = 503;
  await refreshQueries(page);
  await expect(links).toHaveCount(0);
  await expect(panel.locator('tbody tr')).toHaveCount(3);
  await expect(panel.locator('a[href^="/hosts/"]')).toHaveCount(3);
});

for (const permission of ['host.view', 'vm.view']) {
  test('task links respect ' + permission + ' even when both inventories are available', async ({ page }) => {
    await loginAsAdmin(page);
    await page.route('**/api/auth/me', async route => {
      const response = await route.fetch();
      await route.fulfill({ response, json: { ...await response.json(), permissions: [permission] } });
    });
    await mockGet(page, '**/api/hosts', hosts);
    await mockGet(page, '**/api/vms', [current]);
    await mockGet(page, '**/api/tasks/recent?*', { entries: [task] });
    await page.goto(permission === 'vm.view' ? '/vms/aa-01/tasks' : '/hosts/Rack%20%232/tasks');
    const panel = page.getByRole('region', { name: 'Task history' });
    await panel.getByRole('button', { name: 'MIGRATE' }).click();
    const dialog = page.getByRole('dialog');
    for (const surface of [panel, dialog]) {
      await expect(surface.locator(permission === 'vm.view' ? 'a[href^="/vms/"]' : 'a[href^="/hosts/"]').first()).toBeVisible();
      await expect(surface.locator(permission === 'vm.view' ? 'a[href^="/hosts/"]' : 'a[href^="/vms/"]')).toHaveCount(0);
    }
    await expect(dialog).not.toContainText(permission === 'vm.view' ? current.host_id : current.name);
  });
}

for (const outcome of ['success', 'failure', 'interrupted']) {
  test('slow VM task navigation: ' + outcome, async ({ page }) => {
    await loginAsAdmin(page);
    const [vm] = await (await page.request.get('/api/vms')).json();
    await mockGet(page, '**/api/tasks/recent?*', { entries: [
      { ...task, vm_uuid: vm.uuid, vm_name: vm.name, host_id: vm.host_id },
    ] });
    let release!: () => void;
    const ready = new Promise<void>(resolve => { release = resolve; });
    const chunk = '**/VMDetail-*.js';
    await page.route(chunk, async route => {
      await ready;
      if (outcome === 'failure') await route.abort();
      else await route.continue();
    });
    await page.goto('/');
    await page.getByRole('button', { name: /^Recent Tasks/ }).press('Enter');
    const main = page.getByRole('main');
    const loading = main.getByRole('status').filter({ hasText: 'Loading virtual machine' });
    const request = page.waitForRequest(chunk);
    await page.locator('.recent-tasks').getByRole('link', { name: vm.name, exact: true }).press('Enter');
    const pending = await request;
    try {
      await expect(loading).toBeVisible();
      await expect(main).toBeFocused();
      await expect(main.getByRole('heading', { name: 'Fleet activity' })).toHaveCount(0);
      if (outcome === 'interrupted') {
        await page.locator('.sidebar').getByRole('link', { name: 'Dashboard' }).press('Enter');
        await expect(loading).toHaveCount(0);
      }
    } finally {
      release();
    }
    if (outcome === 'success') {
      await checkDestination(page, vm.name);
    } else if (outcome === 'failure') {
      const reset = page.getByRole('alert').getByRole('button', { name: 'Reset to dashboard' });
      await expect(reset).toBeVisible();
      await page.keyboard.press('Tab');
      await expect(reset).toBeFocused();
      await page.keyboard.press('Enter');
    } else {
      const response = await pending.response();
      expect(response?.ok()).toBe(true);
      await response?.finished();
    }
    await expect(loading).toHaveCount(0);
    if (outcome !== 'success') {
      await expect(page).toHaveURL(url => url.pathname === '/');
      await expect(main.getByRole('heading', { name: 'Fleet activity' })).toBeVisible();
    }
  });
}
