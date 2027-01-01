import type { Page } from '@playwright/test';
import { test, expect } from './_test';
import { loginAsAdmin } from './_helpers';
import { mockGet, refreshQueries } from './_queries';

// Screens must not show a value they do not know, nor send one. Everything here
// is synthetic; nothing reaches an agent.

const uuid = '11111111-1111-4111-8111-111111111111';
const gone = '22222222-2222-4222-8222-222222222222';
const vm = (patch: object = {}) => ({ uuid, name: 'fixture-vm', host_id: 'fixture-a', state: 'running', guest_agent: false,
  cpu_count: 4, cpu_usage: 0, mem_total_mb: 1024, mem_usage_mb: 0, disk_total_gb: 1, disk_usage_gb: 0, snapshot_count: 1,
  disks: [], networks: [], tags: [], boot_dev: 'hd', cpu_mode: 'host-model', video_model: 'virtio', ...patch });

async function inventory(page: Page, ...vms: object[]) {
  await loginAsAdmin(page);
  await page.route('**/api/hosts', async route => {
    const [base] = await (await route.fetch()).json();
    await route.fulfill({ json: [{ ...base, id: 'fixture-a', status: 'online', cpu_count: 2, mem_total_mb: 8192, last_seen: new Date().toISOString() }] });
  });
  await mockGet(page, '**/api/migrations', []);
  return mockGet(page, '**/api/vms', vms);
}

test('a VM that hangs or is paused can be forced off, a stopped one cannot', async ({ page }) => {
  const vms = await inventory(page, vm({ state: 'paused' }));
  const forceOff = page.getByRole('menuitem', { name: /Force Off/ });
  for (const [state, enabled] of [['paused', true], ['crashed', true], ['stopped', false]] as const) {
    vms.json = [vm({ state })];
    await page.goto(`/vms/${uuid}`);
    await expect(page.getByText('KVM TOOLS: not reporting')).toBeVisible();
    await page.getByRole('button', { name: /^Actions/i }).click();
    await (enabled ? expect(forceOff).toBeEnabled() : expect(forceOff).toBeDisabled());
  }
});

test('a paused VM can be resumed', async ({ page }) => {
  await inventory(page, vm({ state: 'paused' }));
  const sent: any[] = [];
  await page.route('**/api/command', route => { sent.push(route.request().postDataJSON()); return route.fulfill({ json: { success: true, message: 'Domain resumed' } }); });
  await page.goto(`/vms/${uuid}`);
  await page.getByRole('button', { name: /^Actions/i }).click();
  await page.getByRole('menuitem', { name: /Resume/ }).click();
  await expect.poll(() => sent.map(c => c.action)).toEqual(['START']);
  await page.goto('/hosts/fixture-a/vms');
  await page.getByRole('button', { name: 'Resume' }).click();
  await expect.poll(() => sent.map(c => c.action)).toEqual(['START', 'START']);
});

test('Edit resources shows the values the VM has', async ({ page }) => {
  await inventory(page, vm({ state: 'stopped', cpu_mode: 'maximum', video_model: '' }));
  await page.goto(`/vms/${uuid}/hardware`);
  await page.getByRole('button', { name: 'Edit resources' }).click();
  const selects = page.getByRole('dialog', { name: 'Edit resources — fixture-vm' }).locator('select');
  const shown = () => selects.evaluateAll((all: HTMLSelectElement[]) => all.map(s => s.selectedOptions[0]?.label));
  expect(await shown()).toEqual(['4 vCPUs', 'Hard disk', 'maximum (current)', 'not reported']); // the host has 2 CPUs
});

test('Escape closes only the topmost dialog, and folders can be opened with the keyboard', async ({ page }) => {
  await inventory(page);
  await page.route(/\/api\/storage\/browse\?/, route => {
    const path = new URL(route.request().url()).searchParams.get('path');
    return route.fulfill({ json: { path, entries: path?.endsWith('/iso')
      ? [{ name: 'a.iso', is_dir: false, size: 1 }] : [{ name: 'iso', is_dir: true, size: 0 }] } });
  });
  await mockGet(page, '**/api/storage', [{ host_id: 'fixture-a', name: 'pool', path: '/pool', pool_type: 'dir', state: 'running', capacity_gb: 100, allocation_gb: 10, available_gb: 90 }]);
  await page.goto('/storage');
  const browse = page.getByRole('button', { name: /Browse/ }).first();
  await browse.press('Enter');
  const files = page.getByRole('dialog', { name: /^fixture-a — / });
  await files.getByRole('button', { name: /iso$/ }).focus();
  await page.keyboard.press('Enter');
  await expect(files.getByText('a.iso')).toBeVisible();
  const remove = files.getByRole('button', { name: 'Delete' });
  await remove.press('Enter');
  const confirm = page.getByRole('dialog', { name: 'Delete file?' });
  await expect(confirm).toBeVisible();
  const submit = confirm.getByRole('button', { name: 'Delete' });
  await expect(submit).toBeFocused();
  await page.keyboard.press('Tab');
  await expect(confirm.getByRole('button', { name: 'Cancel' })).toBeFocused();
  await page.keyboard.press('Shift+Tab');
  await expect(submit).toBeFocused();
  await page.keyboard.press('Escape');
  await expect(confirm).toHaveCount(0);
  await expect(files).toBeVisible();
  await expect(remove).toBeFocused();
  await page.keyboard.press('Escape');
  await expect(files).toHaveCount(0);
  await expect(browse).toBeFocused();
});

test('Recent Tasks stay when a refresh fails', async ({ page }) => {
  await page.clock.install();
  await loginAsAdmin(page);
  const tasks = await mockGet(page, /\/api\/tasks\/recent/, { count: 1, entries: [
    { request_id: 'r1', action: 'START', host_id: 'fixture-a', submitted_at: '2026-01-01T00:00:00Z', outcome: 'pending' }] });
  await page.goto('/');
  const pane = page.getByRole('button', { name: /Recent Tasks/ });
  await expect(pane).toBeVisible();
  tasks.status = 503;
  const failed = page.waitForResponse(r => r.url().includes('/api/tasks/recent') && r.status() === 503);
  await refreshQueries(page);
  await failed;
  await page.clock.runFor(10_000);
  await expect(pane).toBeVisible();
});

test('a policy lists VMs that are gone, and says when VMs are not loaded', async ({ page }) => {
  const vms = await inventory(page, vm());
  await mockGet(page, '**/api/snapshot-policies', [
    { id: 'p1', name: 'Nächtlich', enabled: true, vm_uuids: [uuid, gone], every_minutes: 60, retention_keep: 3 }]);
  await page.goto('/snapshots/policies');
  await page.getByRole('button', { name: 'Edit', exact: true }).click();
  const editor = page.getByRole('dialog', { name: 'Edit policy' });
  await expect(editor.getByRole('button', { name: 'Save' })).toBeEnabled(); // its name was accepted before
  await editor.getByRole('checkbox', { name: new RegExp(gone) }).click();
  await expect(editor.getByText('VMs (1 selected)')).toBeVisible();
  await expect(editor.getByText(gone)).toHaveCount(0);
  await page.keyboard.press('Escape');
  await expect(editor).toHaveCount(0);

  vms.status = 503;
  await page.reload();
  await page.getByRole('button', { name: 'Edit', exact: true }).click();
  await expect(editor.getByText('The VMs could not be loaded.')).toBeVisible();
  await expect(editor.getByText('No VMs match.')).toHaveCount(0);
});

test('hosts are sorted by the numbers of their IP address', async ({ page }) => {
  await loginAsAdmin(page);
  await page.route('**/api/hosts', async route => {
    const [base] = await (await route.fetch()).json();
    await route.fulfill({ json: ['198.51.100.10', '198.51.100.9', '198.51.100.101'].map((ip, i) => ({ ...base, id: `fixture-${i}`, ip })) });
  });
  await page.goto('/hosts');
  await page.getByRole('button', { name: 'IP', exact: false }).first().click();
  await expect(page.locator('tbody tr td:nth-child(2)')).toHaveText(['198.51.100.9', '198.51.100.10', '198.51.100.101']);
});

test('hosts are sorted by the length of their uptime', async ({ page }) => {
  await loginAsAdmin(page);
  await page.route('**/api/hosts', async route => {
    const [base] = await (await route.fetch()).json();
    await route.fulfill({ json: Object.entries({ a: '3d 2h 5m', b: '10d 0h 1m', c: '0h 50m', d: '' }).map(([id, uptime]) => ({ ...base, id: `fixture-${id}`, uptime })) });
  });
  await page.goto('/hosts');
  const names = page.locator('tbody tr td:first-child');
  await page.getByRole('button', { name: 'Uptime' }).click();
  await expect(names).toHaveText([/fixture-c/, /fixture-a/, /fixture-b/, /fixture-d/]);
});

test('a VM that a failed host still lists is counted and offered once', async ({ page }) => {
  await loginAsAdmin(page);
  const uuid = '11111111-1111-4111-8111-111111111111';
  const vm = { uuid, name: 'fixture-vm', state: 'running', guest_agent: false, cpu_count: 1, cpu_usage: 0, mem_total_mb: 1024, mem_usage_mb: 0,
    disk_total_gb: 1, disk_usage_gb: 0, snapshot_count: 1, networks: [], tags: [] };
  await mockGet(page, '**/api/vms', [{ ...vm, host_id: 'fixture-new' }, { ...vm, host_id: 'fixture-failed' }]);
  await mockGet(page, '**/api/snapshot-policies', []);
  await page.goto('/');
  await expect(page.getByText('Total VMs').locator('..')).toContainText(/Total VMs\s*1\s*across/i);
  await page.goto('/snapshots');
  await expect(page.getByRole('link', { name: /fixture-vm/ })).toHaveCount(1);
  await page.goto('/m/vms');
  await expect(page.getByText('1 virtual machines')).toBeVisible();
  await page.goto('/snapshots/policies');
  await page.getByRole('button', { name: /New policy/ }).click();
  await expect(page.getByRole('dialog').getByText('fixture-vm')).toHaveCount(1);
});

test('existing snapshots can be deleted where new ones are impossible', async ({ page }) => {
  await inventory(page, vm({ snapshots_blocked_reason: 'raw NVRAM' }));
  await page.route(/\/api\/vms\/snapshots\?/, route => route.fulfill({ json: { snapshots: [
    { name: 'before', creation_time: '2026-01-01 00:00:00 +0000', state: 'shutoff', parent: '', is_current: true }] } }));
  await page.goto(`/snapshots/vm/${uuid}`);
  await expect(page.getByRole('button', { name: /Create Snapshot/ })).toBeDisabled();
  await expect(page.getByRole('button', { name: 'Delete' })).toBeEnabled();
});

test('no feature switch can be used before the switches are known', async ({ page }) => {
  await loginAsAdmin(page);
  const features = await mockGet(page, '**/api/settings', { disable_console: true });
  features.status = 503;
  await page.goto('/settings/general');
  await expect(page.getByText(/^The switches could not be loaded/)).toBeVisible();
  await expect(page.getByRole('checkbox', { name: 'Create VMs' })).toHaveCount(0);

  features.status = 200;
  await page.reload();
  const sent: object[] = [];
  await page.route('**/api/settings/update', route => {
    sent.push(route.request().postDataJSON());
    return route.fulfill({ json: route.request().postDataJSON() });
  });
  await page.getByRole('checkbox', { name: 'Create VMs' }).evaluate((el: HTMLInputElement) => el.click());
  await expect.poll(() => sent).toEqual([{ disable_console: true, disable_vm_create: true }]);
});

test('the maintenance dialog restores focus on Cancel and can be reopened', async ({ page }) => {
  await inventory(page);
  await page.goto('/hosts/fixture-a');
  const enter = page.getByRole('button', { name: 'Enter maintenance', exact: true });
  for (const key of ['Enter', 'Escape']) {
    await enter.press('Enter');
    const dialog = page.getByRole('dialog', { name: /Enter maintenance/ });
    await expect(dialog.getByRole('textbox', { name: 'Reason' })).toBeFocused();
    await dialog.getByRole('button', { name: 'Cancel' }).press(key);
    await expect(dialog).toHaveCount(0);
    await expect(enter).toBeFocused();
  }
});

test('a host cannot be drained while VM migrations are turned off', async ({ page }) => {
  await inventory(page);
  const features = await mockGet(page, '**/api/settings', { disable_migrations: true });
  await page.goto('/hosts/fixture-a');
  await page.getByRole('button', { name: 'Enter maintenance' }).click();
  await expect(page.getByRole('checkbox', { name: /Drain VMs.*turned off in Settings/ })).toBeDisabled();

  features.json = { disable_migrations: false };
  await page.reload();
  await page.getByRole('button', { name: 'Enter maintenance' }).click();
  await expect(page.getByRole('checkbox', { name: 'Drain VMs to other hosts' })).toBeEnabled();
});

test('another provider kind does not keep the addresses of the previous one', async ({ page }) => {
  await loginAsAdmin(page);
  const sent: Record<string, string>[] = [];
  await page.route('**/api/idps/new', route => { sent.push(route.request().postDataJSON()); return route.fulfill({ json: { id: 'x' } }); });
  await mockGet(page, '**/api/idps', []);
  await page.goto('/settings/providers');
  await page.getByRole('button', { name: '+ Add Provider' }).click();
  const kind = page.getByLabel('Kind');
  await kind.selectOption('github');
  await expect(page.getByLabel('Display name')).toHaveValue('GitHub');
  await kind.selectOption('microsoft');
  await expect(page.getByLabel('Display name')).toHaveValue('Microsoft');
  await page.getByLabel('Display name').fill('Our tenant');
  await kind.selectOption('google');
  await page.getByRole('button', { name: 'Create', exact: true }).click();
  await expect.poll(() => sent.length).toBe(1);
  expect(sent[0]).toMatchObject({ name: 'Our tenant', kind: 'google', issuer: 'https://accounts.google.com', auth_url: '', token_url: '', userinfo_url: '' });
});

test('the TLS page warns on the last day, and enrolments are shown without TLS', async ({ page }) => {
  await loginAsAdmin(page);
  const hour = 3_600_000;
  const tls = await mockGet(page, '**/api/tls/status', { enabled: true, not_after: new Date(Date.now() + 5 * hour).toISOString() });
  await mockGet(page, '**/api/ca/enrollment-requests-list', [
    { id: 'e1', host_id: 'fixture-new', csr: '', fingerprint: 'AA:BB', source_ip: '192.0.2.9', submitted_at: '2026-01-01T00:00:00Z', expires_at: '2026-01-01T01:00:00Z', status: 'pending' }]);
  const retired = await mockGet(page, '**/api/hosts/retired', []);
  await page.goto('/settings/tls');
  await expect(page.getByText('Less than a day remaining')).toBeVisible();

  tls.json = { enabled: true, not_after: new Date(Date.now() - 5 * hour).toISOString() };
  await page.reload();
  await expect(page.getByText('Expired today')).toBeVisible();

  tls.json = { enabled: false };
  retired.status = 503;
  await page.reload();
  await expect(page.getByText('TLS is disabled on this server.')).toBeVisible();
  await expect(page.getByText('fixture-new')).toBeVisible();
  await expect(page.getByRole('button', { name: 'Approve' })).toBeEnabled();
  await expect(page.getByText(/^Retired hosts could not be loaded/)).toBeVisible();
  await expect(page.getByText('No retired hosts.')).toHaveCount(0);
});

test('Edit resources stays open with its values when the host refuses the change', async ({ page }) => {
  await inventory(page, vm({ state: 'stopped' }));
  let answer: object = { success: false, message: 'synthetic refusal' };
  await page.route('**/api/command', route => route.fulfill({ json: answer }));
  await page.goto(`/vms/${uuid}/hardware`);
  await page.getByRole('button', { name: 'Edit resources' }).click();
  const dialog = page.getByRole('dialog', { name: 'Edit resources — fixture-vm' });
  const boot = dialog.locator('select').nth(1);
  await boot.selectOption({ index: 1 });
  const chosen = await boot.inputValue();
  expect(chosen).not.toBe('hd');
  await dialog.getByRole('button', { name: 'Apply' }).click();
  await expect(page.getByText(/synthetic refusal/)).toBeVisible();
  await expect(boot).toHaveValue(chosen);
  answer = { success: true, message: 'ok' };
  await dialog.getByRole('button', { name: 'Apply' }).click();
  await expect(dialog).toHaveCount(0);
});

test('a backup schedule by cron is not saved without an expression', async ({ page }) => {
  await loginAsAdmin(page);
  await mockGet(page, '**/api/admin/backup/schedule', { enabled: true, every_hours: 24, cron_expr: '', dest_path: '/backups', retain_count: 7 });
  const saved: any[] = [];
  await page.route('**/api/admin/backup/schedule', route => {
    if (route.request().method() !== 'PUT') return route.fallback();
    saved.push(route.request().postDataJSON());
    return route.fulfill({ json: saved[0] });
  });
  await page.goto('/settings/backup');
  await page.getByRole('radio', { name: 'Cron expression' }).check();
  await page.getByRole('button', { name: 'Save schedule' }).click();
  await expect(page.getByText(/Enter a cron expression/)).toBeVisible();
  expect(saved).toEqual([]);
  await page.getByLabel(/^Cron \(5 fields/).fill('0 3 * * *');
  await page.getByRole('button', { name: 'Save schedule' }).click();
  await expect.poll(() => saved.map(s => s.cron_expr)).toEqual(['0 3 * * *']);
});

test('removing a host whose agent does not answer says what is left to do', async ({ page }) => {
  await inventory(page);
  await page.route('**/api/hosts/fixture-a?**', route => route.request().method() === 'DELETE'
    ? route.fulfill({ json: { agent_retired: false, agent_retire_error: 'no route to host' } }) : route.fallback());
  await page.route('**/api/hosts/fixture-a', route => route.request().method() === 'DELETE'
    ? route.fulfill({ json: { agent_retired: false, agent_retire_error: 'no route to host' } }) : route.fallback());
  await page.goto('/hosts/fixture-a');
  await page.getByRole('button', { name: 'Remove host' }).click();
  const dialog = page.getByRole('dialog');
  await dialog.getByRole('textbox').last().fill('fixture-a');
  await dialog.getByRole('button', { name: 'Remove host' }).click();
  await expect(page).toHaveURL(/\/hosts$/);
  await expect(page.getByText(/agent unreachable \(no route to host\) — clean up manually/)).toBeVisible();
});

test('the TLS page shows when an enrolment was decided', async ({ page }) => {
  await loginAsAdmin(page);
  const never = '0001-01-01T00:00:00Z', at = '2026-01-01T12:30:00Z';
  const entry = { csr: '', fingerprint: 'AA:BB', source_ip: '192.0.2.9', submitted_at: at, expires_at: at, delivered_at: never, approved_at: never, rejected_at: never };
  await mockGet(page, '**/api/ca/enrollment-requests-list', [
    { ...entry, id: 'e1', host_id: 'fixture-rejected', status: 'rejected', rejected_at: at },
    { ...entry, id: 'e2', host_id: 'fixture-approved', status: 'approved', approved_at: at },
    { ...entry, id: 'e3', host_id: 'fixture-expired', status: 'expired' }]);
  await page.goto('/settings/tls');
  await page.getByText('Recent activity (3)').click();
  const shown = await page.evaluate(t => new Date(t).toLocaleString(), at);
  for (const [host, when] of [['rejected', shown], ['approved', shown], ['expired', '—']]) {
    await expect(page.getByRole('row', { name: new RegExp(`^fixture-${host} `) }).getByRole('cell').nth(3)).toHaveText(when);
  }
});

test('the PCI devices of a host show which VM has them', async ({ page }) => {
  await inventory(page, vm({ pci_devices: [{ source_addr: '0000:05:00.0', host_desc: 'synthetic card' }] }));
  await page.route('**/api/hosts', async route => {
    const [base] = await (await route.fetch()).json();
    await route.fulfill({ json: [{ ...base, id: 'fixture-a', status: 'online', host_pci_devices: [
      { address: '05:00.0', type: 'VGA', description: 'synthetic card', iommu_group: 7 },
      { address: '06:00.0', type: 'Audio', description: 'synthetic sound', iommu_group: -1 },
    ] }] });
  });
  await page.goto('/hosts/fixture-a/hardware');
  await expect(page.getByRole('row', { name: /05:00\.0/ }).getByRole('cell').last()).toHaveText('fixture-vm');
  await expect(page.getByRole('row', { name: /06:00\.0/ }).getByRole('cell').last()).toHaveText('—');
  await expect(page.getByRole('row', { name: /06:00\.0/ }).getByRole('cell').nth(3)).toHaveText('—');
});

// The secret of a token is shown only once.
test('a system token shows its secret although the dialog was closed too early', async ({ page }) => {
  await inventory(page);
  let answer = () => {};
  const closed = new Promise<void>((resolve) => { answer = resolve; });
  await page.route('**/api/tokens', async (route) => {
    if (route.request().method() !== 'POST') return route.fallback();
    await closed;
    await route.fulfill({ json: { token: 'synthetic-not-a-credential', record: { id: 'synthetic', name: 'fixture-early' } } });
  });
  await page.goto('/settings/tokens');
  await page.getByRole('button', { name: '+ Create system token' }).click();
  const dialog = page.getByRole('dialog');
  await dialog.getByLabel('Name').fill('fixture-early');
  await dialog.getByRole('button', { name: 'Create', exact: true }).click();
  await expect(dialog.getByRole('button', { name: 'Creating…' })).toBeVisible();
  await dialog.getByRole('button', { name: 'Cancel' }).click();
  await expect(dialog).toHaveCount(0);
  answer();
  await expect(page.getByRole('dialog', { name: 'Token created' }).getByText('synthetic-not-a-credential', { exact: true })).toBeVisible();
});

// The server sends the year 1 for a time that has not come.
test('a time that has not come is not shown as a date', async ({ page }) => {
  await inventory(page);
  const made = await page.request.post('/api/tokens', { data: { name: 'fixture-unused' } });
  expect(made.ok()).toBe(true);
  const { record } = await made.json();
  const unset = record.last_used_at;
  try {
    await page.goto('/settings/tokens');
    await expect(page.getByRole('row', { name: /fixture-unused/ }).getByText('never')).toHaveCount(2); // expires, last used

    await mockGet(page, '**/api/tokens/me', [{ ...record, expires_at: '2100-01-01T00:00:00Z', kind: 'user' }]);
    await page.getByRole('button', { name: 'User menu' }).click();
    await page.getByRole('menuitem', { name: /tokens/i }).click();
    await expect(page.getByRole('dialog', { name: 'My API tokens' }).getByRole('row', { name: /fixture-unused/ }).getByText('never')).toBeVisible();
  } finally {
    await page.request.delete(`/api/tokens/${record.id}`);
  }

  await mockGet(page, '**/api/snapshot-policies', [{ id: 'p', name: 'fixture-policy', enabled: true, vm_uuids: [uuid],
    every_minutes: 60, retention_keep: 3, created_at: '2026-01-01T00:00:00Z', last_run_at: unset }]);
  await page.goto('/snapshots/policies');
  await expect(page.getByRole('row', { name: /fixture-policy/ }).getByRole('cell', { name: '—', exact: true })).toBeVisible();

  await page.route('**/api/hosts', async route => {
    const [base] = await (await route.fetch()).json();
    await route.fulfill({ json: [{ ...base, id: 'fixture-a', status: 'offline', expected_down: true, expected_down_reason: 'new disk', expected_return_at: unset }] });
  });
  await page.goto('/hosts/fixture-a');
  await expect(page.getByTitle('new disk')).toHaveText('expected-down');
  await page.goto('/hosts');
  await expect(page.getByTitle('new disk', { exact: true })).toBeVisible();
});

test('an unsaved note does not move to the page of another VM', async ({ page }) => {
  await inventory(page, vm({ notes: 'about the fixture' }), vm({ uuid: gone, name: 'other-vm', notes: 'about the other' }));
  await page.goto(`/vms/${uuid}`);
  await page.getByRole('link', { name: /VMs|Virtual/ }).first().click();
  await page.getByRole('link', { name: 'other-vm' }).click();
  await expect(page.getByText('about the other')).toBeVisible();
  const notes = page.locator('.panel', { has: page.getByRole('heading', { name: 'Notes' }) });
  await notes.getByRole('button', { name: 'Edit' }).click();
  await notes.getByRole('textbox').fill('only for the other');
  await page.evaluate(() => history.go(-2)); // the Back button's list of earlier pages
  await expect(page).toHaveURL(new RegExp(uuid));
  await expect(page.getByText('fixture-vm').first()).toBeVisible();
  await expect(notes.getByText('about the fixture')).toBeVisible();
  await expect(notes.getByRole('textbox')).toHaveCount(0);
});

test('Edit resources keeps what was entered when the VM changes', async ({ page }) => {
  await page.clock.install();
  const vms = await inventory(page, vm());
  const sent: any[] = [];
  await page.route('**/api/command', route => { sent.push(route.request().postDataJSON()); return route.fulfill({ json: { success: true, message: 'saved' } }); });
  await page.goto(`/vms/${uuid}/hardware`);
  await page.getByRole('button', { name: 'Edit resources' }).click();
  const dialog = page.getByRole('dialog', { name: 'Edit resources — fixture-vm' });
  await dialog.getByRole('button', { name: '4G' }).click();
  vms.json = [vm({ state: 'stopped', cpu_count: 2, boot_dev: 'network' })];
  await refreshQueries(page);
  await expect(dialog.getByLabel('Boot device')).toBeEnabled();
  await expect(dialog.getByLabel('Boot device')).toHaveValue('network'); // not touched: follows the VM
  await expect(dialog.getByLabel('vCPUs')).toHaveValue('2');
  await expect(dialog.getByLabel('Memory (MB)')).toHaveValue('4096');
  await dialog.getByRole('button', { name: 'Apply' }).click();
  await expect.poll(() => sent.map(c => c.params)).toEqual([{ mem_mb: '4096' }]);

  await page.getByRole('button', { name: 'Edit resources' }).click();
  await expect(dialog.getByLabel('Memory (MB)')).toHaveValue('1024'); // a new dialog starts from the VM
});

test('the name in a list opens the page once, or only a new tab', async ({ page, context }) => {
  await inventory(page, vm());
  for (const [list, name] of [['/vms', 'fixture-vm'], ['/hosts', 'fixture-a']]) {
    await page.goto(list);
    const link = page.getByRole('link', { name, exact: true });
    const tab = context.waitForEvent('page');
    await link.click({ modifiers: ['ControlOrMeta'] });
    await (await tab).close();
    await expect(link).toBeVisible(); // the list is still there
    await link.click();
    await expect(link).toHaveCount(0);
    await page.goBack();
    await expect(link).toBeVisible();
  }
});

for (const audit of [true, false]) {
  test(`maintenance drain distinguishes skipped and submitted VMs (audit ${audit})`, async ({ page }) => {
    await inventory(page, vm(), vm({ name: 'moving-vm', uuid: gone }));
    if (!audit) {
      await page.route('**/api/auth/me', async route => {
        const response = await route.fetch();
        await route.fulfill({ response, json: { ...await response.json(),
          permissions: ['host.view', 'host.manage', 'vm.view', 'vm.migrate'] } });
      });
    }
    await mockGet(page, '**/api/settings', { disable_migrations: false });
    const hosts = await mockGet(page, '**/api/hosts', [{ id: 'fixture-a', status: 'online', maintenance_mode: false }]);
    await page.route('**/api/hosts/fixture-a/maintenance/enter', async route => {
      expect(route.request().postDataJSON()).toMatchObject({ drain: true, mode: 'live' });
      hosts.json = [{ id: 'fixture-a', status: 'online', maintenance_mode: true }];
      await route.fulfill({ json: { status: 'ok' } });
    });
    await mockGet(page, '**/api/migrations', [{ id: 'move', vm_name: 'moving-vm', source_host: 'fixture-a',
      dest_host: 'fixture-b', mode: 'live', status: 'running', started_at: 1735689600, progress: 21 }]);
    await page.goto('/hosts/fixture-a');
    await page.getByRole('button', { name: 'Enter maintenance' }).click();
    const dialog = page.getByRole('dialog', { name: /Enter maintenance/ });
    await dialog.getByRole('checkbox', { name: /Drain VMs/ }).check();
    await expect(dialog).toContainText('Skipped VMs');
    await expect(dialog).toContainText(audit ? 'Audit Log' : 'ask an administrator');
    await dialog.getByRole('button', { name: 'Enter & drain' }).click();
    await expect(page.getByText(/Drain requested/)).toBeVisible();
    const notice = page.getByRole('note', { name: 'Maintenance checks' });
    await expect(notice.getByRole('link', { name: 'Audit Log' })).toHaveCount(audit ? 1 : 0);
    if (audit) {
      await mockGet(page, '**/api/audit?*', { total: 1, offset: 0, limit: 50, events: [{
        id: 'skip', at: new Date().toISOString(), action: 'migration.start', resource: 'vm/' + uuid,
        success: false, error: 'Required separation excludes the only peer', detail: { reason: 'drain', source: 'fixture-a' },
      }] });
      await notice.getByRole('link', { name: 'Audit Log' }).click();
      await expect(page.getByRole('row').filter({ hasText: uuid })).toContainText('Required separation');
      await page.goBack();
    }
    await notice.getByRole('link', { name: 'Check remaining VMs' }).click();
    await expect(page.getByText('fixture-vm', { exact: true }).first()).toBeVisible();
    await page.goBack();
    await notice.getByRole('link', { name: 'Migrations' }).click();
    await expect(page.getByText('moving-vm', { exact: true })).toBeVisible();
    await expect(page.getByText('fixture-vm', { exact: true })).toHaveCount(0);
  });
}
