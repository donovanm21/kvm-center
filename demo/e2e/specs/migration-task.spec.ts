import { test, expect } from './_test';
import { loginAsAdmin } from './_helpers';
import { mockGet } from './_queries';

const transfer = {
  id: 'migration-1', vm_name: 'ledger', mode: 'live', source_host: 'source', dest_host: 'dest',
  status: 'running', request_id: 'request #2?+/', started_at: 1735689600, progress: 21,
};
const task = {
  request_id: transfer.request_id, action: 'MIGRATE', vm_name: transfer.vm_name,
  host_id: transfer.source_host, submitted_at: '2025-01-01T00:00:00Z', outcome: 'pending',
  message: 'Transferring disk',
};
const lookup = '**/api/tasks/recent?request_id=*';

test('a running migration opens only its own task and stays open when the move finishes', async ({ page }) => {
  await page.clock.install();
  await loginAsAdmin(page);
  const records = await mockGet(page, '**/api/migrations', [transfer]);
  const tasks = await mockGet(page, lookup, { entries: [task] });
  const reads: URL[] = [];
  page.on('request', r => {
    const u = new URL(r.url());
    if (u.pathname === '/api/tasks/recent' && u.searchParams.has('request_id')) reads.push(u);
  });
  await page.goto('/migrations');
  const open = page.getByRole('button', { name: 'View task', exact: true });
  await expect(open).toBeVisible();
  expect(reads).toHaveLength(0);
  await open.press('Enter');
  const dialog = page.getByRole('dialog');
  await expect(dialog).toContainText('Transferring disk');
  expect(reads[0].searchParams.get('request_id')).toBe(transfer.request_id);
  expect(reads[0].searchParams.get('host_id')).toBe(transfer.source_host);
  records.json = [{ ...transfer, status: 'complete' }];
  tasks.json = { entries: [{ ...task, outcome: 'success', message: 'Moved successfully' }] };
  await page.clock.fastForward(61000);
  await expect(page.locator('tbody tr')).toContainText('complete');
  await expect(dialog).toContainText('Moved successfully');
  await page.keyboard.press('Escape');
  await expect(dialog).toHaveCount(0);
});

test('history keeps its filters and refuses unrelated, missing or restricted tasks', async ({ page }) => {
  await loginAsAdmin(page);
  const past = { ...transfer, mode: 'offline', status: 'failed' };
  await mockGet(page, '**/api/migrations', [past, { ...past, id: 'old', request_id: undefined }]);
  const tasks = await mockGet(page, lookup, { entries: [] });
  await page.goto('/migrations');
  const search = page.getByRole('searchbox', { name: /Filter by VM/ });
  await search.fill('ledger');
  const rows = page.locator('tbody tr');
  await expect(rows).toHaveCount(2);
  await expect(rows.getByRole('button', { name: 'View task' })).toHaveCount(1);
  await rows.getByRole('button', { name: 'View task' }).click();
  const dialog = page.getByRole('dialog');
  await expect(dialog).toContainText('No matching task');
  const retry = dialog.getByRole('button', { name: 'Retry' });
  const own = { ...task, action: 'OFFLINE_MIGRATE', outcome: 'failed', message: 'Transfer failed' };
  for (const change of [{ request_id: 'other' }, { action: 'MIGRATE' }, { host_id: 'another' }, { vm_name: 'different' }]) {
    tasks.json = { entries: [{ ...own, ...change, message: 'unrelated message' }] };
    const received = page.waitForResponse(r => new URL(r.url()).searchParams.has('request_id'));
    await retry.click();
    await received;
    await expect(retry).toBeEnabled();
    await expect(dialog).not.toContainText('unrelated message');
  }
  tasks.status = 503;
  await retry.click();
  await expect(dialog).toContainText('Could not load');
  tasks.status = 200;
  tasks.json = { entries: [own] };
  await retry.click();
  await expect(dialog).toContainText('Transfer failed');
  await page.keyboard.press('Escape');
  await expect(search).toHaveValue('ledger');
  tasks.status = 403;
  await rows.getByRole('button', { name: 'View task' }).click();
  await expect(dialog).toContainText('permission');
  await expect(dialog).not.toContainText('Transfer failed');
});

test('the migration center keeps the selected task through completion and closes on target navigation', async ({ page }) => {
  await page.clock.install();
  await loginAsAdmin(page);
  const [vm] = await (await page.request.get('/api/vms')).json();
  const records = await mockGet(page, '**/api/migrations', [transfer]);
  const tasks = await mockGet(page, lookup, { entries: [{ ...task, vm_uuid: vm.uuid }] });
  await page.goto('/');
  await page.getByRole('button', { name: /1 migrating/ }).click();
  const center = page.getByRole('dialog', { name: /Active migrations/ });
  await center.getByRole('button', { name: 'View task' }).click();
  const details = page.getByRole('dialog', { name: /Task request/ });
  await expect(details).toContainText('Transferring disk');
  await page.keyboard.press('Escape');
  await expect(center).toBeVisible();
  await expect(details).toHaveCount(0);
  await center.getByRole('button', { name: 'View task' }).click();
  await expect(details).toBeVisible();
  records.json = [{ ...transfer, status: 'complete' }];
  tasks.json = { entries: [{ ...task, vm_uuid: vm.uuid, outcome: 'success', message: 'Destination verified' }] };
  await page.clock.fastForward(61000);
  await expect(center).toContainText('No migrations');
  await expect(details).toContainText('Destination verified');
  await details.locator('a[href^="/vms/"]').click();
  await expect(page.getByRole('dialog')).toHaveCount(0);
  await expect(page).toHaveURL(url => url.pathname === '/vms/' + encodeURIComponent(vm.uuid));
});

test('completed migration keeps the full source cleanup warning readable', async ({ page }) => {
  await loginAsAdmin(page);
  const detail = 'Source definition may remain. Do not start the source VM. Its disks were retained. Check source autostart before restarting the host.';
  await mockGet(page, '**/api/migrations', [{ ...transfer, mode: 'offline', status: 'complete', detail }]);
  await page.goto('/migrations');
  const cell = page.getByRole('cell', { name: detail });
  await expect(cell).toBeVisible();
  expect(await cell.evaluate(el => el.scrollWidth <= el.clientWidth && el.scrollHeight <= el.clientHeight)).toBe(true);
});

test('source warnings are a filterable subset of completed offline moves', async ({ page }) => {
  await loginAsAdmin(page);
  const detail = 'Source definition may remain. Do not start the source VM. Its disks were retained. Source autostart disabled.';
  const moved = { ...transfer, mode: 'offline', status: 'complete', progress: 100, detail };
  await mockGet(page, '**/api/migrations', [
    moved,
    { ...moved, id: 'another', vm_name: 'archive', request_id: undefined,
      detail: 'Source definition may remain. Do not start the source VM. Its disks were retained. Check source autostart before restarting the host.; the guest did not shut down within 60 seconds, so its power was cut' },
    { ...moved, id: 'normal', detail: 'Migration completed successfully' },
    { ...moved, id: 'older', detail: undefined },
    { ...moved, id: 'live', mode: 'live' },
    { ...moved, id: 'failed', status: 'failed', error: 'Storage unavailable' },
    { ...transfer, id: 'running', vm_name: 'active-guest', mode: 'offline', detail },
  ]);
  await page.goto('/migrations');
  const warnings = page.getByRole('button', { name: '2 source warnings' });
  await expect(warnings).toBeVisible();
  const successful = page.locator('.panel', { has: warnings });
  await expect(successful.getByText('Successful', { exact: true })).toBeVisible();
  await expect(successful.getByText('5', { exact: true })).toBeVisible();
  await expect(page.getByRole('cell', { name: /complete.*Check source/i })).toHaveCount(2);
  await warnings.press('Enter');
  const rows = page.locator('tbody tr');
  await expect(rows).toHaveCount(2);
  await expect(warnings).toHaveAttribute('aria-pressed', 'true');
  await expect(rows.first()).toContainText('complete');
  await expect(rows.getByRole('button', { name: 'View task' })).toHaveCount(1);
  await expect(page.getByText('active-guest')).toBeVisible();
  await page.getByRole('searchbox', { name: /Filter by VM/ }).fill('archive');
  await expect(rows).toHaveCount(1);
  await expect(rows).toContainText('Check source autostart before restarting');
  await expect(rows).toContainText('power was cut');
  await page.getByRole('combobox', { name: 'Mode' }).selectOption('live');
  await expect(page.getByText('No migrations match the current filters.')).toBeVisible();
  await page.getByRole('button', { name: 'Clear', exact: true }).click();
  await expect(rows).toHaveCount(6);
  await expect(warnings).toHaveAttribute('aria-pressed', 'false');
  await page.getByRole('combobox', { name: 'Status' }).selectOption('complete');
  await expect(rows).toHaveCount(5);
  await page.getByRole('combobox', { name: 'Status' }).selectOption({ label: 'Source warning' });
  await expect(rows).toHaveCount(2);
});
