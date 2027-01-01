import { test, expect } from '@playwright/test';
import { loginAsAdminMobile } from './_helpers';
import { refreshQueries } from './_queries';

test('Overview follows changes to the reader role on reconnect', async ({ page, request }) => {
  await page.clock.install();
  await loginAsAdminMobile(page);
  const suffix = Date.now();
  const name = 'Overview reader ' + suffix;
  const permissions = ['host.view', 'vm.view'];
  const role = await page.request.post('/api/roles', { data: { name, permissions } });
  expect(role.ok()).toBe(true);
  const { id } = await role.json();
  const user = { username: 'overview-' + suffix, password: 'synthetic-password' };
  expect((await page.request.post('/api/users', { data: { ...user, role_ids: [id], enabled: true } })).ok()).toBe(true);
  // The independent administrator session changes the role while Overview stays open.
  expect((await request.post('/api/auth/login', { data: { username: 'admin', password: 'demo-password' } })).ok()).toBe(true);
  await page.request.post('/api/auth/logout');
  expect((await page.request.post('/api/auth/login', { data: user })).ok()).toBe(true);
  await page.goto('/m');
  const overview = page.getByTestId('mobile-dashboard');
  const counts = overview.locator('.m-stat-value');
  const cards = overview.locator('.m-card');
  await expect(counts.nth(3)).toHaveText(/^[1-9]/);
  await expect(cards.first()).toBeVisible();

  const update = async (grants: string[]) => {
    const result = await request.put('/api/roles/' + id, { data: { name, permissions: grants } });
    expect(result.ok()).toBe(true);
    await refreshQueries(page);
  };
  await update(['host.view']);
  for (const path of ['/api/vms', '/api/migrations']) {
    expect((await page.request.get(path)).status()).toBe(403);
  }
  await expect(counts).toHaveText([/^\d+\/\d+$/, '—', '—', '—']);
  await expect(cards).toHaveCount(0);

  await update(['vm.view']);
  expect((await page.request.get('/api/hosts')).status()).toBe(403);
  await expect(counts.nth(0)).toHaveText('—');
  await expect(counts.nth(3)).toHaveText(/^[1-9]/);
  await expect(cards.first()).toBeVisible();

  await update(permissions);
  await expect(counts.nth(0)).toHaveText(/^\d+\/\d+$/);
  await expect(overview.getByText('unavailable', { exact: true })).toHaveCount(0);
});
