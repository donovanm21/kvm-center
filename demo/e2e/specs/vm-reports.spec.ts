import { expect, test } from './_test';
import { loginAsAdmin } from './_helpers';
import { hostReports, uuid } from './_vm_reports';

test('review duplicate UUIDs before starting and refresh after convergence', async ({ page }) => {
  await loginAsAdmin(page);
  const inventory = await hostReports(page);
  await page.goto('/vms/' + uuid);
  const reports = page.getByRole('region', { name: 'VM host reports' });
  await expect(reports.getByRole('listitem')).toHaveCount(2);
  await expect(reports.getByRole('listitem').first()).toContainText('Shown here');
  await expect(reports.getByRole('listitem').first()).toContainText('stopped');
  await expect(reports.getByRole('listitem').last()).toContainText('ledger-old');
  await expect(reports.getByRole('listitem').last()).toContainText('paused');
  await expect(reports.locator('time')).toHaveCount(2);
  await expect(reports.getByRole('link', { name: 'Migration history' })).toHaveAttribute('href', '/migrations?vm_uuid=' + uuid);
  const actions = page.getByRole('button', { name: /^Actions/i });
  await actions.click();
  const start = page.getByRole('menuitem', { name: /▶ Start/ });
  await expect(start).toBeDisabled();
  await page.keyboard.press('Escape');
  const peer = reports.getByRole('link', { name: 'Rack B #2' });
  await expect(peer).toHaveAttribute('href', '/hosts/Rack%20B%20%232/vms');
  await peer.press('Enter');
  const row = page.getByRole('row').filter({ hasText: 'ledger-old' });
  await expect(row).toContainText('Multiple hosts');
  await expect(row.getByRole('button', { name: 'Resume' })).toBeDisabled();
  await page.goBack();
  await expect(reports).toBeVisible();
  inventory.vms[1] = { ...inventory.vms[1], uuid: 'another-uuid', name: 'ledger' };
  await reports.getByRole('button', { name: 'Refresh inventory' }).click();
  await expect(reports).toHaveCount(0);
  await actions.click();
  await expect(start).toBeEnabled();
  expect(inventory.commands).toBe(0);
});

test('offline reports stay visible and recovery controls follow server health', async ({ page }) => {
  await loginAsAdmin(page);
  const inventory = await hostReports(page);
  inventory.hosts[1].status = 'offline';
  inventory.hosts[1].last_seen = '2024-01-01T00:00:00Z';
  await page.goto('/vms/' + uuid);
  const reports = page.getByRole('region', { name: 'VM host reports' });
  await expect(reports).toContainText(/offline/i);
  await expect(reports.locator('time').last()).toHaveAttribute('datetime', inventory.hosts[1].last_seen);
  const actions = page.getByRole('button', { name: /^Actions/i });
  await actions.click();
  await expect(page.getByRole('menuitem', { name: /▶ Start/ })).toBeEnabled();
  await page.keyboard.press('Escape');
  inventory.hosts[1].status = 'online';
  inventory.hosts[1].last_seen = new Date().toISOString();
  inventory.vms[0].state = 'running';
  await reports.getByRole('button', { name: 'Refresh inventory' }).click();
  await expect(reports.getByRole('listitem').first()).toContainText('running');
  await actions.click();
  await expect(page.getByRole('menuitem', { name: /Shutdown/ })).toBeEnabled();
  await expect(page.getByRole('menuitem', { name: /Force Off/ })).toBeEnabled();
  expect(inventory.commands).toBe(0);
});

test('VM-only readers see VM reports without host metadata or host links', async ({ page }) => {
  await page.route('**/api/auth/me', async route => {
    const response = await route.fetch();
    await route.fulfill({ response, json: { ...await response.json(), permissions: ['vm.view'] } });
  });
  await loginAsAdmin(page);
  await hostReports(page);
  await page.goto('/vms/' + uuid);
  const reports = page.getByRole('region', { name: 'VM host reports' });
  await expect(reports).toContainText('ledger-old');
  await expect(reports.locator('a[href^="/hosts/"], time')).toHaveCount(0);
  await expect(reports).toContainText(/host status unavailable/i);
});

test('migration history follows the UUID through renames and excludes replacement guests', async ({ page }) => {
  await loginAsAdmin(page);
  await hostReports(page);
  const move = { id: 'one', vm_uuid: uuid.toUpperCase(), vm_name: 'original-name', source_host: 'rack-a',
    dest_host: 'rack-b', status: 'complete', mode: 'offline', progress: 100, started_at: 1700000000 };
  await page.route('**/api/migrations', route => route.fulfill({ json: [
    move, { ...move, id: 'two', vm_uuid: 'different', vm_name: 'ledger' },
    { ...move, id: 'legacy', vm_uuid: undefined, vm_name: 'ledger' },
  ] }));
  await page.goto('/vms/' + uuid);
  await page.getByRole('region', { name: 'VM host reports' }).getByRole('link', { name: 'Migration history' }).click();
  const rows = page.locator('tbody tr');
  await expect(rows).toHaveCount(1);
  await expect(rows).toContainText('original-name');
  await expect(page.getByText(uuid, { exact: true })).toBeVisible();
  await page.reload();
  await expect(rows).toHaveCount(1);
  await page.getByRole('button', { name: 'Clear', exact: true }).click();
  await expect(rows).toHaveCount(3);
  await expect(page).toHaveURL(/\/migrations$/);
  await page.goBack();
  await expect(page).toHaveURL(/\/vms\//);
});
