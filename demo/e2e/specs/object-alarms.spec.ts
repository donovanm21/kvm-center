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
  await expect(page.getByText('Alarm history requires alarm.view permission.')).toBeVisible();
  await expect(page.getByRole('link', { name: 'Alarms', exact: true })).toHaveCount(0);
  expect((await page.request.get('/api/alarms/episodes?scope=fleet')).status()).toBe(403);
  await expect(page.getByRole('link', { name: 'Fleet Alarms' })).toHaveCount(0);
  await page.goto('/alarms');
  await expect(page.getByText('Fleet alarms require alarm.view permission.')).toBeVisible();
  expect(calls).toEqual([]);
});

test('fleet links to one VM occurrence, keeps filters on Back and refuses expired links', async ({ page }) => {
  await loginAsAdmin(page);
  const [vm] = await (await page.request.get('/api/vms')).json();
  const raised = { vm_uuid: vm.uuid, target: 'old-name', metric: 'vm.unexpectedly_stopped',
    severity: 'critical', fired_at: '2026-05-01T10:00:00Z' };
  const entries = Array.from({ length: 11 }, (_, i) => ({ ...raised, id: 'vm-' + i, name: 'Guest unavailable ' + i }));
  const body = { entries, evaluated_at: raised.fired_at };
  const fleet = await mockGet(page, '**/api/alarms/episodes?scope=fleet', { ...body, entries: [...entries,
    { ...entries[0], id: 'paused', paused: true }, { ...entries[0], id: 'info', severity: 'info' },
    { ...entries[0], id: 'missing', vm_uuid: 'removed', target: vm.name, name: 'Retired guest' }] });
  const object = await mockGet(page, '**/api/alarms/episodes?vm_uuid=*', body);
  await page.getByRole('link', { name: 'Fleet Alarms' }).click();
  const panel = page.getByRole('region', { name: 'Fleet alarms' });
  await expect(panel.getByText('Retired guest', { exact: false })).toBeVisible();
  await expect(panel.getByRole('link', { name: 'Retired guest' })).toHaveCount(0);
  const status = panel.getByLabel('Alarm status');
  const severity = panel.getByLabel('Severity');
  const search = panel.getByRole('searchbox');
  await status.selectOption('paused');
  await expect(panel.locator('tbody tr')).toHaveCount(1);
  await status.selectOption('active');
  await severity.selectOption('critical');
  await search.fill('OLD-name');
  await panel.getByLabel('Rows').selectOption('10');
  await panel.getByTitle('Next', { exact: true }).click();
  await expect(panel.locator('tbody tr')).toHaveCount(1);
  await expect(panel.locator('tbody')).toContainText(vm.name);
  await panel.getByRole('link', { name: 'Guest unavailable 10' }).press('Enter');
  expect(new URL(page.url()).pathname).toBe('/vms/' + vm.uuid + '/alarms');
  expect(new URL(page.url()).searchParams.get('occurrence')).toBe('vm-10');
  const detail = page.getByRole('region', { name: 'Alarm history' });
  await expect(detail.locator('tbody tr')).toHaveCount(1);
  await expect(detail.locator('tbody')).toContainText('Guest unavailable 10');
  object.json = { ...body, entries: entries.slice(0, 10) };
  await detail.getByRole('button', { name: 'Refresh' }).click();
  await expect(detail).toContainText('This occurrence is no longer available');
  await expect(detail.getByRole('button', { name: 'Acknowledge' })).toHaveCount(0);
  await page.goBack();
  await expect(status).toHaveValue('active');
  await expect(severity).toHaveValue('critical');
  await expect(search).toHaveValue('OLD-name');
  await expect(panel.getByLabel('Rows')).toHaveValue('10');
  await expect(panel.locator('tbody tr')).toHaveCount(1);
  await expect(panel.locator('tbody')).toContainText('Guest unavailable 10');
  await panel.getByRole('button', { name: 'Clear filters' }).click();
  await expect(search).toHaveValue('');
  await expect(status).toHaveValue('');
  await expect(severity).toHaveValue('');
  await expect(panel.getByTitle('Previous', { exact: true })).toBeDisabled();
  fleet.status = 503;
  await panel.getByRole('button', { name: 'Refresh' }).click();
  await expect(panel).toContainText('showing last known data; refresh failed.');
  await expect(panel).not.toContainText('No recorded alarms');
});

test('fleet history opens the recovered host occurrence even after the rule fires again', async ({ page }) => {
  await loginAsAdmin(page);
  const [host] = await (await page.request.get('/api/hosts')).json();
  const active = { id: 'new', host_id: host.id, target: host.id, metric: 'host.cpu_percent', name: 'CPU pressure',
    message: host.id + ': host.cpu_percent 92%', severity: 'warning', fired_at: '2026-05-01T10:00:00Z' };
  const ended = { ...active, id: 'first', fired_at: '2026-05-01T09:00:00Z', ack_by: 'On duty',
    ack_at: '2026-05-01T09:30:00Z', ended_at: '2026-05-01T09:50:00Z', end_reason: 'recovered' };
  const body = { entries: [active, ended], evaluated_at: active.fired_at };
  await mockGet(page, '**/api/alarms/episodes?scope=fleet', body);
  await mockGet(page, '**/api/alarms/episodes?host_id=*', body);
  await page.goto('/alarms');
  const panel = page.getByRole('region', { name: 'Fleet alarms' });
  for (const filter of ['pending', 'acknowledged', 'ended']) {
    await panel.getByLabel('Alarm status').selectOption(filter);
    await expect(panel.locator('tbody tr')).toHaveCount(1);
    await expect(panel.locator('tbody')).toContainText(filter === 'pending' ? 'Pending' : 'On duty');
  }
  await panel.getByRole('link', { name: 'CPU pressure' }).click();
  const detail = page.getByRole('region', { name: 'Alarm history' });
  await expect(detail.locator('tbody')).toContainText('Recovered');
  await expect(detail.getByRole('button', { name: 'Acknowledge' })).toHaveCount(0);
  await detail.getByRole('button', { name: 'Show all alarms for this object' }).click();
  await expect(detail.locator('tbody tr')).toHaveCount(2);
});

test('a delegated reader sees history without administration or acknowledgment, and loses cached rows on denial', async ({ page }) => {
  await loginAsAdmin(page);
  await page.goto('/settings/roles');
  await page.getByRole('button', { name: /Add Role/ }).click();
  const form = page.getByRole('dialog');
  await expect(form.getByRole('checkbox', { name: /^alarm\.view/ })).toBeVisible();
  await expect(form.getByRole('checkbox', { name: /^alarm\.acknowledge/ })).toBeVisible();
  const [vm] = await (await page.request.get('/api/vms')).json();
  const role = await page.request.post('/api/roles', { data: {
    name: 'Alarm reader', permissions: ['alarm.view', 'vm.view', 'host.view'],
  } });
  expect(role.ok()).toBe(true);
  const user = { username: 'alarm-delegated-reader', password: 'synthetic-password' };
  expect((await page.request.post('/api/users', { data: { ...user, role_ids: [(await role.json()).id], enabled: true } })).ok()).toBe(true);
  await page.request.post('/api/auth/logout');
  expect((await page.request.post('/api/auth/login', { data: user })).ok()).toBe(true);
  const path = '/api/alarms/episodes?vm_uuid=' + encodeURIComponent(vm.uuid);
  expect((await page.request.get('/api/alarms/episodes?scope=fleet')).status()).toBe(200);
  expect((await page.request.get(path)).status()).toBe(200);
  expect((await page.request.post(path + '&acknowledge=unknown')).status()).toBe(403);
  for (const restricted of ['/api/roles', '/api/alarms', '/api/users']) {
    expect((await page.request.get(restricted)).status()).toBe(403);
  }
  const fired = '2026-06-11T10:00:00Z';
  const body = { evaluated_at: fired, entries: [{ id: 'alert', name: 'Delegated alert', severity: 'critical',
    vm_uuid: vm.uuid, metric: 'vm.unexpectedly_stopped', target: vm.name, fired_at: fired }] };
  await mockGet(page, '**/api/alarms/episodes?scope=fleet', body);
  const object = await mockGet(page, '**/api/alarms/episodes?vm_uuid=*', body);
  await page.goto('/alarms');
  await expect(page.getByRole('link', { name: 'Fleet Alarms' })).toBeVisible();
  await expect(page.getByRole('link', { name: 'Settings', exact: true })).toHaveCount(0);
  await expect(page.getByRole('button', { name: 'Acknowledge' })).toHaveCount(0);
  await page.getByRole('link', { name: 'Delegated alert' }).click();
  const panel = page.getByRole('region', { name: 'Alarm history' });
  await expect(panel).toContainText('Delegated alert');
  await expect(panel.getByRole('button', { name: 'Acknowledge' })).toHaveCount(0);
  object.status = 403;
  await panel.getByRole('button', { name: 'Refresh' }).click();
  await expect(page.getByText('Alarm history access denied.')).toBeVisible();
  await expect(page.getByText('Delegated alert')).toHaveCount(0);
});

test('a responder without inventory access can acknowledge only the selected occurrence', async ({ page }) => {
  await loginAsAdmin(page);
  const role = await page.request.post('/api/roles', { data: {
    name: 'Alarm responder', permissions: ['alarm.view', 'alarm.acknowledge'],
  } });
  expect(role.ok()).toBe(true);
  const user = { username: 'alarm-responder', password: 'synthetic-password' };
  expect((await page.request.post('/api/users', { data: { ...user, role_ids: [(await role.json()).id], enabled: true } })).ok()).toBe(true);
  await page.request.post('/api/auth/logout');
  expect((await page.request.post('/api/auth/login', { data: user })).ok()).toBe(true);
  expect((await page.request.get('/api/hosts')).status()).toBe(403);
  expect((await page.request.get('/api/alarms')).status()).toBe(403);
  const fired = '2026-06-11T10:00:00Z';
  const entry = { id: 'exact', name: 'Hot host', severity: 'warning', host_id: 'a+b', target: 'a+b',
    metric: 'host.cpu_percent', message: 'CPU pressure', fired_at: fired };
  const body = { evaluated_at: fired, entries: [entry] };
  const fleet = await mockGet(page, '**/api/alarms/episodes?scope=fleet', body);
  await page.route('**/api/alarms/episodes?*acknowledge=*', async route => {
    expect(route.request().method()).toBe('POST');
    const q = new URL(route.request().url()).searchParams;
    expect(Array.from(q.entries())).toEqual([['host_id', 'a+b'], ['acknowledge', 'exact']]);
    const acknowledged = { ...entry, ack_at: fired, ack_by: user.username };
    fleet.json = { ...body, entries: [acknowledged] };
    await route.fulfill({ json: acknowledged });
  });
  await page.goto('/alarms');
  const panel = page.getByRole('region', { name: 'Fleet alarms' });
  await expect(panel).toContainText('Hot host');
  await expect(panel.getByRole('link')).toHaveCount(0);
  await panel.getByRole('button', { name: 'Acknowledge' }).click();
  await expect(panel.locator('tbody')).toContainText(user.username);
  await expect(panel.getByRole('button', { name: 'Acknowledge' })).toHaveCount(0);
});
