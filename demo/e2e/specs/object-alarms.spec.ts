import { expect, test } from '@playwright/test';
import { loginAsAdmin } from './_helpers';
import { mockGet } from './_queries';

test('host and VM links open the scoped alarm API', async ({ page }) => {
  await loginAsAdmin(page);
  for (const [type, key, field] of [['hosts', 'id', 'host_id'], ['vms', 'uuid', 'vm_uuid']]) {
    const [row] = await (await page.request.get('/api/' + type)).json();
    await page.goto('/' + type + '/' + encodeURIComponent(row[key]));
    const request = page.waitForResponse(r => {
      const url = new URL(r.url());
      return url.pathname === '/api/alarms/episodes' && url.searchParams.get(field) === row[key];
    });
    await page.getByRole('link', { name: 'Alarms', exact: true }).click();
    const response = await request;
    expect(response.status()).toBe(200);
    expect(Array.isArray((await response.json()).entries)).toBe(true);
    await expect(page.getByRole('region', { name: 'Alarm history' })).toBeVisible();
  }
});

test('VM acknowledgment stays with the occurrence and recovery retains the actor', async ({ page }) => {
  await loginAsAdmin(page);
  const [vm] = await (await page.request.get('/api/vms')).json();
  const raised = { id: 'first', vm_uuid: vm.uuid, target: 'original-name', name: 'Guest unavailable',
    metric: 'vm.unexpectedly_stopped', severity: 'critical', fired_at: '2026-05-01T10:00:00Z' };
  const body = { evaluated_at: '2026-05-01T10:00:30Z', entries: [raised,
    { ...raised, vm_uuid: 'another', id: 'other', name: 'Unrelated' }] };
  const acked = { ...raised, ack_at: '2026-05-01T10:01:00Z', ack_by: 'On duty' };
  const endpoint = await mockGet(page, '**/api/alarms/episodes?vm_uuid=*', body);
  await page.route('**/api/alarms/episodes?*acknowledge=*', async route => {
    const request = route.request();
    const params = new URL(request.url()).searchParams;
    expect(request.method()).toBe('POST');
    expect(params.get('vm_uuid')).toBe(vm.uuid);
    expect(params.get('acknowledge')).toBe(raised.id);
    endpoint.json = { ...body, entries: [acked] };
    await route.fulfill({ json: acked });
  });
  await page.goto('/vms/' + encodeURIComponent(vm.uuid) + '/alarms');
  const panel = page.getByRole('region', { name: 'Alarm history' });
  await expect(panel).toContainText('original-name');
  await expect(panel).not.toContainText('Unrelated');
  await panel.getByRole('button', { name: 'Acknowledge' }).press('Enter');
  await expect(panel).toContainText('On duty');
  await expect(panel.locator('tbody')).toContainText('Active');
  endpoint.json = { ...body, entries: [{ ...raised, id: 'next', paused: true },
    { ...acked, end_reason: 'recovered', ended_at: '2026-05-01T10:03:00Z' }] };
  await panel.getByRole('button', { name: 'Refresh' }).click();
  await expect(panel.locator('tbody')).toContainText('Evaluation paused');
  await panel.getByRole('combobox', { name: 'Alarm status' }).selectOption('ended');
  await expect(panel.locator('tbody')).toContainText('Recovered');
  await expect(panel.locator('tbody')).toContainText('On duty');
  await panel.getByRole('combobox', { name: 'Alarm status' }).selectOption('pending');
  await expect(panel.getByRole('button', { name: 'Acknowledge' })).toBeVisible();
  await expect(panel).not.toContainText('On duty');
});

test('host alarm failures and competing acknowledgments are visible', async ({ page }) => {
  await loginAsAdmin(page);
  const [host] = await (await page.request.get('/api/hosts')).json();
  const entry = { id: 'pressure', host_id: host.id, target: 'Primary', metric: 'pool.used_percent', name: 'Space',
    message: 'Primary: pool.used_percent 92%', severity: 'warning', fired_at: '2026-05-01T10:00:00Z' };
  const body = { entries: [entry], evaluated_at: entry.fired_at };
  const endpoint = await mockGet(page, '**/api/alarms/episodes?host_id=*', body);
  endpoint.status = 503;
  await page.route('**/api/alarms/episodes?*acknowledge=*', async route => {
    endpoint.json = { ...body, entries: [{ ...entry, ack_by: 'Another admin', ack_at: entry.fired_at }] };
    await route.fulfill({ status: 409, json: { error: 'Already acknowledged' } });
  });
  await page.goto('/hosts/' + encodeURIComponent(host.id) + '/alarms');
  const panel = page.getByRole('region', { name: 'Alarm history' });
  await expect(panel).toContainText('Alarm history unavailable');
  await expect(panel).not.toContainText('No recorded alarms');
  endpoint.status = 200;
  await panel.getByRole('button', { name: 'Refresh' }).click();
  await panel.getByRole('button', { name: 'Acknowledge' }).click();
  await expect(panel.getByRole('alert')).toContainText('Already acknowledged');
  await expect(panel).toContainText('Another admin');
  await expect(panel.getByRole('button', { name: 'Acknowledge' })).toHaveCount(0);
});

test('a viewer cannot request alarm history from an object or direct link', async ({ page }) => {
  await loginAsAdmin(page);
  const [host] = await (await page.request.get('/api/hosts')).json();
  const user = { username: 'alarm-history-viewer', password: 'synthetic-password' };
  const created = await page.request.post('/api/users', { data: { ...user, role_ids: ['role_viewer'], enabled: true } });
  expect(created.ok()).toBe(true);
  await page.request.post('/api/auth/logout');
  expect((await page.request.post('/api/auth/login', { data: user })).ok()).toBe(true);
  const url = '/api/alarms/episodes?host_id=' + encodeURIComponent(host.id);
  expect((await page.request.get(url)).status()).toBe(403);
  const calls: string[] = [];
  page.on('request', r => { if (r.url().includes('/api/alarms/')) calls.push(r.url()); });
  await page.goto('/hosts/' + encodeURIComponent(host.id) + '/alarms');
  await expect(page.getByText('Alarm history requires user.manage permission.')).toBeVisible();
  await expect(page.getByRole('link', { name: 'Alarms', exact: true })).toHaveCount(0);
  expect(calls).toEqual([]);
});
