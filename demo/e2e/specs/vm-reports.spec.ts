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

test('an offline peer blocks power-on until the conflicting definition leaves inventory', async ({ page }) => {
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
  await expect(page.getByRole('menuitem', { name: /▶ Start/ })).toBeDisabled();
  await page.keyboard.press('Escape');
  inventory.hosts[1].status = 'online';
  inventory.hosts[1].last_seen = new Date().toISOString();
  inventory.vms[0].state = 'running';
  await reports.getByRole('button', { name: 'Refresh inventory' }).click();
  await expect(reports.getByRole('listitem').first()).toContainText('running');
  await actions.click();
  await expect(page.getByRole('menuitem', { name: /Shutdown/ })).toBeEnabled();
  await expect(page.getByRole('menuitem', { name: /Force Off/ })).toBeEnabled();
  await page.keyboard.press('Escape');
  inventory.vms[0].state = 'stopped';
  inventory.vms.pop();
  await reports.getByRole('button', { name: 'Refresh inventory' }).click();
  await expect(reports).toHaveCount(0);
  await actions.click();
  await expect(page.getByRole('menuitem', { name: /▶ Start/ })).toBeEnabled();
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

test('a silent host prevents snapshot revert in both views and immediate power cycle after an edit', async ({ page }) => {
  await loginAsAdmin(page);
  const inventory = await hostReports(page);
  inventory.vms[0].state = 'running';
  inventory.vms[0].snapshot_count = 1;
  inventory.vms[0].cpu_count = 1;
  inventory.hosts[0].cpu_count = 4;
  inventory.hosts[1].status = 'offline';
  await page.route('**/api/vms/snapshots?*', route => route.fulfill({ json: {
    snapshots: [{ name: 'previous', state: 'running', creation_time: '2026-01-01' }],
  } }));
  for (const path of ['/vms/' + uuid + '/snapshots', '/snapshots/vm/' + uuid]) {
    await page.goto(path);
    const row = page.getByRole('row', { name: /previous/ });
    await expect(row.getByRole('button', { name: 'Revert' })).toBeDisabled();
    await expect(row.getByRole('button', { name: 'Delete' })).toBeEnabled();
  }
  const sent: string[] = [];
  let answer: object = { success: true, message: 'saved', requires_reboot: true };
  await page.route('**/api/command', route => {
    sent.push(route.request().postDataJSON().action);
    return route.fulfill({ json: answer });
  });
  const dialog = page.getByRole('dialog');
  const raise = async () => {
    await page.goto('/vms/' + uuid + '/hardware');
    await page.getByRole('button', { name: 'Edit resources' }).click();
    await dialog.locator('select').first().selectOption('2');
    await dialog.getByRole('button', { name: 'Apply' }).click();
  };
  await raise();
  await expect(dialog.getByRole('button', { name: 'Restart now' })).toBeDisabled();
  await expect(dialog).toContainText('multiple hosts');
  await dialog.getByRole('button', { name: 'Later' }).click();
  expect(sent).toEqual(['EDIT_VM']);
  answer = { success: false, message: "cannot raise the VM's vCPU cap while it's running" };
  await raise();
  await expect(dialog.getByRole('button', { name: /raise cap/ })).toBeDisabled();
  await expect(dialog).toContainText('multiple hosts');
  await dialog.getByRole('button', { name: 'Cancel' }).click();
  expect(sent).toEqual(['EDIT_VM', 'EDIT_VM']);
});
