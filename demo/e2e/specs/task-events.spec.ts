import { expect, test } from './_test';
import { loginAsAdmin } from './_helpers';
import { mockGet } from './_queries';

const task = {
  request_id: 'Case+7 /?#', action: 'MIGRATE', host_id: 'host-a', vm_name: 'ledger',
  submitted_at: '2026-01-02T03:04:05Z', outcome: 'pending',
  last_progress: { request_id: 'Case+7 /?#', reported_at: 1767323100, progress_pct: 37, phase: 'copying' },
};
const event = {
  id: 'ev1', at: task.submitted_at, actor_name: 'operator', action: 'migration.start', success: false,
  detail: { request_id: task.request_id, outcome: 'pending' },
};

test('recent task shows live progress and refreshes the audit trail on completion', async ({ page }) => {
  await page.clock.install();
  await loginAsAdmin(page);
  const tasks = await mockGet(page, '**/api/tasks/recent?*', { entries: [task] });
  const audit = await mockGet(page, '**/api/audit?*', { request_id: task.request_id, events: [event], total: 1 });
  await page.goto('/');
  await page.getByRole('button', { name: /^Recent Tasks/ }).click();
  const request = page.waitForRequest(r => new URL(r.url()).pathname === '/api/audit');
  await page.locator('.recent-tasks .task-action').click();
  const dialog = page.getByRole('dialog');
  await expect(dialog.getByRole('progressbar')).toHaveAttribute('value', '37');
  await expect(dialog.locator('time')).toHaveAttribute('datetime', new Date(task.last_progress.reported_at * 1000).toISOString());
  expect(new URL((await request).url()).searchParams.get('request_id')).toBe(task.request_id);
  const trail = dialog.getByRole('region', { name: 'Audit events' });
  await expect(trail).toContainText('operator');
  await expect(trail).toContainText('pending');
  await expect(trail).not.toContainText('failed');
  audit.json = { request_id: task.request_id, total: 2, events: [
    { ...event, id: 'ev2', action: 'command.reconciled', detail: { ...event.detail, outcome: 'failed' },
      error: 'Destination unavailable' }, event,
  ] };
  tasks.json = { entries: [{ ...task, outcome: 'failed' }] };
  await page.clock.fastForward(6000);
  await expect(trail.getByRole('listitem')).toHaveCount(2);
  await expect(trail.getByRole('listitem').first()).toContainText('Destination unavailable');
  await expect(dialog.getByRole('progressbar')).toHaveCount(0);
  await expect(dialog).toContainText('37%');
});

test('object tasks distinguish unavailable, legacy and empty audit history and show manual resolution', async ({ page }) => {
  await loginAsAdmin(page);
  const [host] = await (await page.request.get('/api/hosts')).json();
  await mockGet(page, '**/api/tasks/recent?*', { entries: [{ ...task, host_id: host.id, outcome: 'unknown' }] });
  const audit = await mockGet(page, '**/api/audit?*', { events: [{ ...event, actor_name: 'unrelated' }], total: 1 });
  await page.goto('/hosts/' + encodeURIComponent(host.id) + '/tasks');
  await page.getByRole('region', { name: 'Task history' }).getByRole('button', { name: task.action }).click();
  const trail = page.getByRole('region', { name: 'Audit events' });
  await expect(trail).toContainText('unavailable');
  await expect(trail).not.toContainText('unrelated');
  const refresh = trail.getByRole('button', { name: /Refresh/ });
  audit.json = { request_id: task.request_id, events: null, total: 0 };
  await refresh.click();
  await expect(trail).toContainText('No retained events');
  audit.json = { request_id: task.request_id, total: 3, events: [
    { ...event, action: 'command.resolved', resource: 'request/' + task.request_id, detail: { outcome: 'failed', note: 'Verified on host' } },
    { ...event, id: 'timeout', action: 'command.stranded', detail: { request_id: task.request_id } },
    { ...event, id: 'cancel', action: 'command.cancel', success: true, detail: { request_id: task.request_id } },
  ] };
  await refresh.click();
  await expect(trail).toContainText('Verified on host');
  await expect(trail.getByRole('listitem').nth(1)).toContainText('Agent timeout · unknown');
  await expect(trail.getByRole('listitem').last()).toContainText('Cancellation request · accepted');
  audit.status = 403;
  await refresh.click();
  await expect(trail).toContainText('unavailable');
  await expect(trail).not.toContainText('Verified on host');
});

test('task progress is visible without requesting audit data for a restricted user', async ({ page }) => {
  await page.goto('/login');
  await page.locator('#login-username').fill('viewer');
  await page.locator('#login-password').fill('demo-viewer');
  await page.getByRole('button', { name: /sign in|log in|login/i }).click();
  await page.getByRole('link', { name: /dashboard/i }).waitFor({ state: 'visible' });
  expect((await page.request.get('/api/audit?request_id=viewer-probe')).status()).toBe(403);
  expect((await page.request.get('/api/admin/command-log/evidence?request_id=viewer-probe')).status()).toBe(403);
  await mockGet(page, '**/api/tasks/recent?*', { entries: [task, {
    ...task, action: 'START', request_id: 'power-task', last_progress: undefined,
  }] });
  let reads = 0;
  await page.route('**/api/admin/command-log/evidence?*', route => { reads++; return route.abort(); });
  await page.route('**/api/audit?*', route => { reads++; return route.abort(); });
  await page.goto('/');
  await page.getByRole('button', { name: /^Recent Tasks/ }).click();
  const actions = page.locator('.recent-tasks .task-action');
  await actions.filter({ hasText: 'MIGRATE' }).click();
  await expect(page.getByRole('dialog').getByRole('progressbar')).toBeVisible();
  await expect(page.getByRole('region', { name: 'Audit events' })).toHaveCount(0);
  await page.keyboard.press('Escape');
  await actions.filter({ hasText: 'START' }).click();
  await expect(page.getByRole('dialog')).toContainText('power-task');
  await expect(page.getByRole('button', { name: 'Check agent' })).toHaveCount(0);
  await page.keyboard.press('Escape');
  expect(reads).toBe(0);
});

test('the audit API filters the seeded log before pagination for an administrator', async ({ page }) => {
  await loginAsAdmin(page);
  const reply = await page.request.get('/api/audit?limit=1');
  expect((await reply.json()).total).toBeGreaterThan(0);
  const filtered = await page.request.get('/api/audit', { params: { request_id: task.request_id, limit: 1 } });
  expect(filtered.ok()).toBeTruthy();
  const data = await filtered.json();
  expect(data.request_id).toBe(task.request_id);
  expect(data.total).toBe(0);
  expect(data.events ?? []).toHaveLength(0);
});

test('power task checks the recorded agent on demand and discards stale reports', async ({ page }) => {
  await loginAsAdmin(page);
  const power = { ...task, action: 'START', outcome: 'failed' };
  await mockGet(page, '**/api/tasks/recent?*', { entries: [power] });
  const report = { request_id: power.request_id, host_id: power.host_id, checked_at: task.submitted_at,
    outcome: 'unknown', dispatch: { worker_returned: false, cancellation_requested: true,
      target_admission_closed: true, unresolved_admissions: 1, power_dispatch_drained: false } };
  const endpoint = '**/api/admin/command-log/evidence?*';
  const agent = await mockGet(page, endpoint, report);
  const reads: URL[] = [];
  page.on('request', request => {
    const url = new URL(request.url());
    if (url.pathname === '/api/admin/command-log/evidence') reads.push(url);
  });
  await page.goto('/');
  await page.getByRole('button', { name: /^Recent Tasks/ }).click();
  const open = page.locator('.recent-tasks .task-action');
  await open.click();
  const panel = page.getByRole('region', { name: 'Power command' });
  const check = panel.getByRole('button', { name: 'Check agent' });
  await expect(check).toBeVisible();
  expect(reads).toHaveLength(0);
  await check.press('Enter');
  await expect(panel).toContainText('Drain unconfirmed');
  expect(reads[0].searchParams.get('request_id')).toBe(power.request_id);
  await expect(panel).toContainText('Requested');
  await expect(panel.getByText('1', { exact: true })).toBeVisible();
  await expect(page.getByRole('dialog')).toContainText('failed');
  agent.json = { ...report, outcome: 'success', dispatch: { ...report.dispatch,
    worker_returned: true, unresolved_admissions: 0, power_dispatch_drained: true } };
  await check.click();
  await expect(panel).toContainText('Drained');
  await expect(panel).toContainText('Verify VM state and other writers independently');
  agent.status = 502;
  await check.click();
  await expect(panel).toContainText('unavailable');
  await expect(panel).not.toContainText('Drained');
  agent.status = 200;
  agent.json = { ...report, request_id: 'other' };
  await check.click();
  await expect(check).toBeEnabled();
  await expect(panel).toContainText('unavailable');
  agent.json = { ...report, dispatch: undefined };
  await check.click();
  await expect(panel).toContainText('No worker or dispatch details');
  await page.keyboard.press('Escape');
  await open.click();
  await expect(panel).not.toContainText('Agent outcome');
  expect(reads).toHaveLength(5);
});
