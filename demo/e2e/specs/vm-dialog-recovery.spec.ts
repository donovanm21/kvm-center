import { test, expect } from '@playwright/test';
import { loginAsAdminMobile } from './_helpers';
import { refreshQueries } from './_queries';

test('VM actions stay closed after inventory access returns', async ({ page, request }) => {
  await page.clock.install();
  await loginAsAdminMobile(page);
  const suffix = Date.now();
  const name = 'Snapshot operator ' + suffix;
  const permissions = ['host.view', 'vm.view', 'vm.snapshot'];
  const role = await page.request.post('/api/roles', { data: { name, permissions } });
  expect(role.ok()).toBe(true);
  const { id } = await role.json();
  const user = { username: 'snapshot-' + suffix, password: 'synthetic-password' };
  expect((await page.request.post('/api/users', { data: { ...user, role_ids: [id], enabled: true } })).ok()).toBe(true);
  // Change the role from an independent administrator session.
  expect((await request.post('/api/auth/login', { data: { username: 'admin', password: 'demo-password' } })).ok()).toBe(true);
  await page.request.post('/api/auth/logout');
  expect((await page.request.post('/api/auth/login', { data: user })).ok()).toBe(true);
  const [vm] = await (await page.request.get('/api/vms')).json();
  await page.goto('/vms/' + encodeURIComponent(vm.uuid));
  const dialog = page.getByRole('dialog');
  const openSnapshot = async () => {
    await page.getByRole('button', { name: /Actions/ }).click();
    await page.getByRole('menuitem', { name: /Snapshot/ }).click();
    await expect(dialog).toBeVisible();
    await expect(dialog.locator(':focus')).toHaveCount(1);
  };
  const update = async (grants: string[]) => {
    expect((await request.put('/api/roles/' + id, { data: { name, permissions: grants } })).ok()).toBe(true);
    await refreshQueries(page);
  };
  await openSnapshot();
  await update(['host.view']);
  await expect(page.getByText('VM inventory unavailable. Retry by refreshing the page.')).toBeVisible();
  await expect(dialog).toHaveCount(0);
  await update(permissions);
  await expect(page.locator('.object-path [aria-current]')).toHaveText(vm.name);
  await expect(dialog).toHaveCount(0);
  await openSnapshot();
  await page.keyboard.press('Escape');
  await expect(dialog).toHaveCount(0);
});
