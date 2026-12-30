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
  await mockGet(page, '**/api/tasks/recent?*', { entries: [task] });
  let reads = 0;
  await page.route('**/api/audit?*', route => { reads++; return route.abort(); });
  await page.goto('/');
  await page.getByRole('button', { name: /^Recent Tasks/ }).click();
  await page.locator('.recent-tasks .task-action').click();
  await expect(page.getByRole('dialog').getByRole('progressbar')).toBeVisible();
  await expect(page.getByRole('region', { name: 'Audit events' })).toHaveCount(0);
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
