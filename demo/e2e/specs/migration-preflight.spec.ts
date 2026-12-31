import type { Page } from '@playwright/test';
import { test, expect } from './_test';
import { loginAsAdmin } from './_helpers';

const uuid = '11111111-1111-4111-8111-111111111111';
async function fixture(page: Page, state: string, status = 'online', age = 0, migrations: () => unknown[] = () => [], targets = () => [{ id: 'fixture-target', status: 'online' }], diskType = 'qcow2') {
  const observed = Date.now() - age;
  await page.route('**/api/hosts', async route => {
    const response = await route.fetch();
    const [base] = await response.json();
    await route.fulfill({ json: [
      { ...base, id: 'fixture-source', ip: '192.0.2.10', mtls_ready: true, status, last_seen: new Date(observed).toISOString(), maintenance_mode: false },
      ...targets().map((target, i) => ({ ...base, ip: `192.0.2.${20 + i}`, last_seen: new Date(observed).toISOString(), maintenance_mode: false, mem_free_mb: 8192, ...target })),
    ] });
  });
  await page.route('**/api/vms', async route => {
    const response = await route.fetch();
    const [base] = await response.json();
    await route.fulfill({ json: [{ ...base, uuid, name: 'fixture-migration-vm', host_id: 'fixture-source', state, mem_total_mb: 256, cpu_mode: 'host-model', disk_type: diskType, snapshot_count: 0, pci_devices: [] }] });
  });
  await page.route('**/api/migrations', route => route.fulfill({ json: migrations() }));
  await loginAsAdmin(page);
  await page.goto(`/vms/${uuid}`);
  await page.getByRole('button', { name: /^Actions/i }).click();
  await page.getByRole('menuitem', { name: /Migrate/ }).click();
  return page.getByRole('dialog');
}

for (const scenario of [
  { state: 'stopped', status: 'online', age: 0, reason: /Reported state: stopped/ },
  { state: 'unknown', status: 'online', age: 0, reason: /Reported state: unknown/ },
  { state: 'running', status: 'offline', age: 0, reason: /Source host is available/ },
  { state: 'running', status: 'online', age: 180_000, reason: /Source observation is missing or stale/ },
]) test(`live preflight blocks ${scenario.state}/${scenario.status}/age${scenario.age} without changing offline mode`, async ({ page }) => {
  const commands: string[] = [];
  await page.route('**/api/command', async route => { commands.push(route.request().postDataJSON().action); await route.fulfill({ status: 409, json: { error: 'Synthetic request intercepted' } }); });
  const modal = await fixture(page, scenario.state, scenario.status, scenario.age);
  // A VM that is off is not shut down, and stays off.
  const stopped = scenario.state === 'stopped', submit = stopped ? 'Migrate' : 'Shut Down & Migrate';
  await expect(modal.getByRole('button', { name: submit, exact: true })).toBeEnabled();
  await modal.getByRole('tab', { name: 'Live', exact: true }).click();
  await expect(modal.getByRole('button', { name: 'Live Migrate', exact: true })).toBeDisabled();
  await expect(modal.getByText(scenario.reason)).toBeVisible();
  expect(commands).toEqual([]);
  await modal.getByRole('tab', { name: 'Offline (Recommended)', exact: true }).click();
  await expect(modal.getByText(stopped ? /It stays off/ : /Shuts down the VM.*starts it there/)).toBeVisible();
  await modal.getByRole('button', { name: submit, exact: true }).click();
  await expect.poll(() => commands).toEqual(['OFFLINE_MIGRATE']);
});

test('fresh running source submits live action and surfaces execution-time rejection', async ({ page }) => {
  let command: Record<string, unknown> | undefined;
  await page.route('**/api/command', async route => {
    command = route.request().postDataJSON();
    await route.fulfill({ status: 409, json: { success: false, message: 'Source stopped before execution; no live migration started.' } });
  });
  const modal = await fixture(page, 'running');
  await modal.getByRole('tab', { name: 'Live', exact: true }).click();
  await expect(modal.getByRole('button', { name: 'Live Migrate', exact: true })).toBeEnabled();
  await modal.getByRole('button', { name: 'Live Migrate', exact: true }).click();
  await expect(page.getByText('MIGRATE failed: Source stopped before execution; no live migration started.', { exact: true })).toBeVisible();
  expect(command).toMatchObject({ action: 'MIGRATE', vm_uuid: uuid, host_id: 'fixture-source', params: { destination: '192.0.2.20' } });
  await expect(modal.getByRole('button', { name: 'Live Migrate', exact: true })).toBeEnabled();
});

// Disks on LVM volumes are always raw, and can only be moved live.
test('a VM with a raw disk can be moved live', async ({ page }) => {
  let params: Record<string, string> | undefined;
  await page.route('**/api/command', async route => {
    params = route.request().postDataJSON().params;
    await route.fulfill({ status: 409, json: { error: 'Synthetic request intercepted' } });
  });
  const modal = await fixture(page, 'running', 'online', 0, undefined, undefined, 'raw');
  await modal.getByRole('tab', { name: 'Live', exact: true }).click();
  await modal.getByRole('button', { name: 'Live Migrate', exact: true }).click();
  await expect.poll(() => params).toMatchObject({ destination: '192.0.2.20', copy_storage: 'true' });
});

test('an open live dialog ages out stale source telemetry', async ({ page }) => {
  await page.clock.install();
  let calls = 0;
  await page.route('**/api/command', async route => { calls++; await route.fulfill({ status: 409, json: { error: 'Synthetic interception' } }); });
  const modal = await fixture(page, 'running');
  await modal.getByRole('tab', { name: 'Live', exact: true }).click();
  await expect(modal.getByRole('button', { name: 'Live Migrate', exact: true })).toBeEnabled();
  await page.clock.fastForward(121_000);
  await expect(modal.getByRole('button', { name: 'Live Migrate', exact: true })).toBeDisabled();
  await expect(modal.getByText(/Source observation is missing or stale/)).toBeVisible();
  expect(calls).toBe(0);
});

for (const result of [
  { status: 'complete', detail: 'Migration completed successfully', shown: 'Migration completed successfully' },
  { status: 'failed', detail: 'Copying the disk', error: 'The destination disk is full', shown: 'The destination disk is full' },
]) test(`a migration that is ${result.status} is found by record, not by clock, and says so`, async ({ page }) => {
  const { shown, ...outcome } = result;
  const record = { vm_name: 'fixture-migration-vm', source_host: 'fixture-source', dest_host: 'fixture-target', mode: 'offline', transport: 'tls', phase: 'complete', progress: 100 };
  // The server's clock is an hour behind the browser's.
  const started = Math.floor(Date.now() / 1000) - 3600;
  const old = { ...record, id: 'old', status: 'failed', error: 'An earlier attempt', started_at: started - 60 };
  let records: unknown[] = [old];
  await page.route('**/api/command', async route => {
    records = [old, { ...record, ...outcome, id: 'new', started_at: started }];
    await route.fulfill({ json: { success: true, message: 'ok' } });
  });
  const modal = await fixture(page, 'running', 'online', 0, () => records);
  await modal.getByRole('button', { name: 'Shut Down & Migrate', exact: true }).click();
  await expect(modal.getByText(shown)).toBeVisible();
  await expect(modal.getByText('An earlier attempt')).toHaveCount(0);
  await expect(modal.getByText(/^Migration — fixture-migration-vm$/)).toBeVisible();
  await expect(modal.getByText(/Run in background/)).toHaveCount(0);
  await expect(modal.getByRole('button', { name: 'Cancel' })).toHaveCount(0);
  await modal.getByRole('button', { name: 'Close', exact: true }).click();
  await expect(modal).toHaveCount(0);
  await expect(page).toHaveURL(new RegExp(uuid));
});

test('the VM goes to the host that the target list shows', async ({ page }) => {
  await page.clock.install();
  let status = 'online';
  const destinations: string[] = [];
  await page.route('**/api/command', async route => {
    destinations.push(route.request().postDataJSON().params.destination);
    await route.fulfill({ status: 409, json: { error: 'Synthetic request intercepted' } });
  });
  const targets = () => ['a1', 'a2', 'a3', 'a4', 'a5', 'a6', 'b1'].map(id => ({ id, status: id === 'a2' ? status : 'online' }));
  const modal = await fixture(page, 'stopped', 'online', 0, undefined, targets);
  const list = modal.locator('select').first();
  const filter = modal.getByLabel('Filter destination hosts');
  const migrate = modal.getByRole('button', { name: 'Migrate', exact: true });
  const submitted = async (ip: string) => { destinations.length = 0; await migrate.click(); await expect.poll(() => destinations).toEqual([ip]); };

  // A filter that leaves out the chosen host chooses another one.
  await list.selectOption('a2');
  await filter.fill('b1');
  await expect(list).toHaveValue('b1');
  await submitted('192.0.2.26');
  // The choice stays, although it is not one of the first five hosts.
  await filter.fill('');
  await expect(list).toHaveValue('b1');
  await submitted('192.0.2.26');
  // No match, no target.
  await filter.fill('nothing');
  await expect(modal.getByText('No hosts match "nothing"')).toHaveCount(1);
  await expect(migrate).toBeDisabled();
  // A chosen host that goes offline is not replaced by another one.
  await filter.fill('');
  await list.selectOption('a2');
  await expect(migrate).toBeEnabled();
  status = 'offline';
  await page.clock.fastForward(61_000);
  await expect(migrate).toBeDisabled();
  await expect(list).toHaveValue('a2');
});

for (const [state, submit, enabled] of [['stopped', 'Migrate', true], ['running', 'Shut Down & Migrate', false]] as const)
  test(`little free memory on the target ${enabled ? 'does not keep' : 'keeps'} a ${state} VM from moving offline`, async ({ page }) => {
    const modal = await fixture(page, state, 'online', 0, () => [], () => [{ id: 'fixture-target', status: 'online', mem_free_mb: 100 } as any]);
    await expect(modal.getByText('100 MiB free, VM needs 256 MiB')).toBeVisible();
    const button = modal.getByRole('button', { name: submit, exact: true });
    await (enabled ? expect(button).toBeEnabled() : expect(button).toBeDisabled());
  });

test('mTLS chosen for one target is not kept for a target without a certificate', async ({ page }) => {
  const sent: Record<string, string>[] = [];
  await page.route('**/api/command', async route => {
    sent.push(route.request().postDataJSON().params);
    await route.fulfill({ status: 409, json: { error: 'Synthetic request intercepted' } });
  });
  const targets = () => [{ id: 'a1', status: 'online', mtls_ready: true }, { id: 'a2', status: 'online', mtls_ready: false }];
  const modal = await fixture(page, 'stopped', 'online', 0, undefined, targets);
  await modal.getByRole('button', { name: 'mTLS (Recommended)' }).click();
  await modal.locator('select').first().selectOption('a2');
  await expect(modal.getByText(/Using SSH fallback/)).toBeVisible();
  await modal.getByRole('button', { name: 'Migrate', exact: true }).click();
  await expect.poll(() => sent.length).toBe(1);
  expect(sent[0]).toMatchObject({ destination: '192.0.2.21' });
  expect(sent[0]).not.toHaveProperty('migration_transport');
  // For the first target the choice still holds.
  await modal.locator('select').first().selectOption('a1');
  await modal.getByRole('button', { name: 'Migrate', exact: true }).click();
  await expect.poll(() => sent.length).toBe(2);
  expect(sent[1]).toMatchObject({ destination: '192.0.2.20', migration_transport: 'tls' });
});

test('Advanced preselects a storage pool that is active', async ({ page }) => {
  const pool = { host_id: 'fixture-target', path: '/pool', pool_type: 'dir', capacity_gb: 100, allocation_gb: 10, available_gb: 90 };
  await page.route('**/api/storage?host=fixture-target', route => route.fulfill({ json: [
    { ...pool, name: 'default', state: 'inactive' },
    { ...pool, name: 'images', state: 'running' },
  ] }));
  let params: Record<string, string> = {};
  await page.route('**/api/command', async route => {
    params = route.request().postDataJSON().params;
    await route.fulfill({ status: 409, json: { error: 'Synthetic request intercepted' } });
  });
  const modal = await fixture(page, 'stopped');
  await modal.getByRole('button', { name: /Advanced/ }).click();
  const pools = modal.locator('select').last();
  await expect(pools).toHaveValue('images');
  await expect(pools.locator('option', { hasText: 'default — inactive' })).toBeDisabled();
  await modal.getByRole('button', { name: 'Migrate', exact: true }).click();
  await expect.poll(() => params.target_pool).toBe('images');
});

test('migration progress and cancellation follow the submitted request when names collide', async ({ page }) => {
  let records: unknown[] = [];
  let submittedID = '';
  const cancellations: string[] = [];
  await page.route('**/api/command', route => {
    submittedID = route.request().postDataJSON().request_id;
    const base = { vm_name: 'fixture-migration-vm', mode: 'offline', transport: 'tls', status: 'running' };
    records = [
      { ...base, id: 'other', request_id: 'unrelated', started_at: 200, source_host: 'another-host',
        dest_host: 'another-peer', phase: 'unrelated copy', progress: 91 },
      { ...base, id: 'mine', request_id: submittedID || 'issued-by-server', started_at: 100, source_host: 'fixture-source',
        dest_host: 'fixture-target', phase: 'copying my disk', progress: 34 },
    ];
    return route.fulfill({ json: { success: true, message: 'ok' } });
  });
  await page.route('**/api/migrations/cancel?*', route => {
    cancellations.push(new URL(route.request().url()).searchParams.get('id')!);
    return route.fulfill({ json: { status: 'ok' } });
  });
  const modal = await fixture(page, 'stopped', 'online', 0, () => records);
  await modal.getByRole('button', { name: 'Migrate', exact: true }).click();
  await expect(modal).toContainText('copying my disk');
  await expect(modal).not.toContainText('unrelated copy');
  expect(submittedID).toMatch(/^req_[0-9a-f]{32}$/);
  await modal.getByRole('button', { name: 'Cancel', exact: true }).click();
  await page.getByRole('button', { name: 'Cancel migration', exact: true }).click();
  await expect.poll(() => cancellations).toEqual(['mine']);
});

test('a migration without a matching request cannot be cancelled from the submit dialog', async ({ page }) => {
  let records: unknown[] = [];
  await page.route('**/api/command', route => {
    const base = { vm_name: 'fixture-migration-vm', source_host: 'fixture-source', dest_host: 'fixture-target',
      mode: 'offline', status: 'running', progress: 23, phase: 'other transfer' };
    records = [{ ...base, id: 'legacy' }, { ...base, id: 'different', request_id: 'another-request' }];
    return route.fulfill({ json: { success: true } });
  });
  const modal = await fixture(page, 'stopped', 'online', 0, () => records);
  await modal.getByRole('button', { name: 'Migrate', exact: true }).click();
  await expect(page.locator('.topbar-mig-badge')).toContainText('2 migrating');
  await expect(modal).toContainText('Waiting for a matching migration record');
  await expect(modal).not.toContainText('other transfer');
  await expect(modal.getByRole('button', { name: 'Cancel', exact: true })).toHaveCount(0);
});

test('live storage guidance matches the requested copy and resets after closing', async ({ page }) => {
  const copies: string[] = [];
  await page.route('**/api/command', route => {
    const request = route.request().postDataJSON();
    if (request.action === 'MIGRATE') copies.push(request.params.copy_storage);
    return route.fulfill({ status: 409, json: { error: 'Synthetic request intercepted' } });
  });
  const modal = await fixture(page, 'running');
  const live = modal.getByRole('tab', { name: 'Live', exact: true });
  const copy = modal.getByRole('checkbox', { name: /Copy storage/ });
  const submit = modal.getByRole('button', { name: 'Live Migrate', exact: true });
  const retained = modal.getByText(/Original disk files remain on the source/);
  const shared = modal.getByText(/Both hosts must already have access to the same disks/);
  await live.click();
  await expect(copy).toBeChecked();
  await copy.uncheck();
  await expect(modal).not.toContainText('Copies the full disk image');
  await expect(shared).toBeVisible();
  await expect(retained).toHaveCount(0);
  await submit.click();
  await expect.poll(() => copies).toEqual(['false']);
  await expect(submit).toBeEnabled();
  await modal.getByRole('button', { name: 'Cancel', exact: true }).click();
  await page.getByRole('button', { name: /^Actions/i }).click();
  await page.getByRole('menuitem', { name: /Migrate/ }).click();
  await live.click();
  await expect(copy).toBeChecked();
  await expect(shared).toHaveCount(0);
  await expect(retained).toBeVisible();
  await submit.click();
  await expect.poll(() => copies).toEqual(['false', 'true']);
});

test('handoff with a retained source warns in the completed migration dialog', async ({ page }) => {
  const detail = 'Source definition may remain. Do not start the source VM. Its disks were retained. Source autostart disabled.';
  let records: unknown[] = [];
  await page.route('**/api/command', async route => {
    records = [{ id: 'new', vm_name: 'fixture-migration-vm', source_host: 'fixture-source', dest_host: 'fixture-target',
      mode: 'offline', status: 'complete', phase: 'complete', progress: 100, detail, started_at: Math.floor(Date.now() / 1000) }];
    await route.fulfill({ json: { success: true, message: 'ok' } });
  });
  const modal = await fixture(page, 'running', 'online', 0, () => records);
  await modal.getByRole('button', { name: 'Shut Down & Migrate', exact: true }).click();
  await expect(modal.getByRole('alert')).toHaveText(detail);
  await expect(modal.getByText('Check source')).toBeVisible();
  await expect(modal.getByRole('button', { name: 'Cancel' })).toHaveCount(0);
});
