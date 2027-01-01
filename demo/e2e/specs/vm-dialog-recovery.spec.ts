import { test, expect } from '@playwright/test';
import { loginAsAdminMobile } from './_helpers';
import { holdAnswers, mockGet, refreshQueries } from './_queries';

for (const [action, permission, connected] of [
  ['Snapshot', 'vm.view'],
  ['Snapshot', 'vm.snapshot'],
  ['Revert', 'vm.snapshot'],
  ['Delete', 'vm.snapshot'],
  ['Delete', 'vm.snapshot', 'connected'],
  ['Migrate', 'vm.migrate'],
  ['Delete VM', 'vm.delete'],
]) {
  test(`${action} stays closed after ${permission} returns${connected ? " on a live stream" : ""}`, async ({ page, request }) => {
    if (connected) test.setTimeout(75_000);
    else await page.clock.install();
    await loginAsAdminMobile(page);
    const suffix = Date.now();
    const name = 'VM operator ' + suffix;
    const permissions = ['host.view', 'vm.view', permission === 'vm.view' ? 'vm.snapshot' : permission];
    const role = await page.request.post('/api/roles', { data: { name, permissions } });
    expect(role.ok()).toBe(true);
    const { id } = await role.json();
    const user = { username: 'operator-' + suffix, password: 'synthetic-password' };
    expect((await page.request.post('/api/users', { data: { ...user, role_ids: [id], enabled: true } })).ok()).toBe(true);
    // Change the role from an independent administrator session.
    expect((await request.post('/api/auth/login', { data: { username: 'admin', password: 'demo-password' } })).ok()).toBe(true);
    await page.request.post('/api/auth/logout');
    expect((await page.request.post('/api/auth/login', { data: user })).ok()).toBe(true);
    const [vm] = await (await page.request.get('/api/vms')).json();
    // Refuse each stream connection on demand to trigger a real session refresh.
    const stream = connected || permission === 'vm.view' ? null : await mockGet(page, '**/api/events', {});
    if (stream) stream.status = 403;
    let release = stream && holdAnswers(stream);
    const snapshotRow = action === 'Revert' || action === 'Delete';
    if (snapshotRow) {
      await mockGet(page, '**/api/vms/snapshots?*', { snapshots: [{ name: 'clean', state: 'running' }] });
    }
    await page.goto('/vms/' + encodeURIComponent(vm.uuid) + (snapshotRow ? '/snapshots' : ''));
    const rowButton = page.getByRole('row').filter({ hasText: 'clean' }).getByRole('button', { name: action, exact: true });
    const dialog = page.getByRole('dialog');
    const openAction = async () => {
      if (snapshotRow) {
        await rowButton.click();
      } else {
        await page.getByRole('button', { name: /Actions/ }).click();
        await page.getByRole('menuitem', { name: new RegExp(action) }).click();
      }
      await expect(dialog).toBeVisible();
      await expect(dialog.locator(':focus')).toHaveCount(1);
    };
    const update = async (grants: string[]) => {
      expect((await request.put('/api/roles/' + id, { data: { name, permissions: grants } })).ok()).toBe(true);
      if (connected) return;
      if (!stream || !release) return refreshQueries(page);
      const refreshed = page.waitForResponse(r => r.url().endsWith('/api/auth/me'));
      release();
      release = holdAnswers(stream);
      const me = await (await refreshed).json();
      expect(me.permissions).toContain('vm.view');
      expect(me.permissions.includes(permission)).toBe(grants.includes(permission));
      // Let the stream reconnect before the administrator restores the role.
      if (!grants.includes(permission)) await page.clock.fastForward(6000);
    };
    await openAction();
    let sessionReads = 0;
    page.on('request', r => { if (r.url().endsWith('/api/auth/me')) sessionReads++; });
    await update(stream || connected ? ['host.view', 'vm.view'] : ['host.view']);
    if (connected) await expect(rowButton).toBeDisabled({ timeout: 25_000 });
    if (stream || connected) await expect(page.locator('.object-path [aria-current]')).toHaveText(snapshotRow ? 'Snapshots' : vm.name);
    else await expect(page.getByText('VM inventory unavailable. Retry by refreshing the page.')).toBeVisible();
    await expect(dialog).toHaveCount(0);
    if (snapshotRow) await expect(rowButton).toBeDisabled();
    await update(permissions);
    if (snapshotRow) await expect(rowButton).toBeEnabled({ timeout: connected ? 25_000 : 8_000 });
    if (connected) expect(sessionReads).toBe(0);
    await expect(page.locator('.object-path [aria-current]')).toHaveText(snapshotRow ? 'Snapshots' : vm.name);
    await expect(dialog).toHaveCount(0);
    await openAction();
    await page.keyboard.press('Escape');
    await expect(dialog).toHaveCount(0);
  });
}
