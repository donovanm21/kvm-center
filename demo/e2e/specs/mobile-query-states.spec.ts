import { test, expect } from '@playwright/test';
import { loginAsAdmin } from './_helpers';
import { holdAnswers, mockGet, refreshQueries } from './_queries';

// The phone lists may say "none" only after a successful answer (issue #138).

const host = { id: 'fixture-a', ip: '192.0.2.10', agent_port: 8081, cpu_usage: 10, cpu_count: 4, mem_usage: 25,
  mem_total_mb: 4096, mem_free_mb: 3072, vm_count: 1, status: 'online', last_seen: '2026-01-15T12:00:00Z' };
const vm = { uuid: '11111111-1111-4111-8111-111111111111', name: 'fixture-vm', host_id: 'fixture-a', state: 'stopped',
  cpu_count: 1, cpu_usage: 0, mem_total_mb: 1024, mem_usage_mb: 0, disks: [], networks: [], tags: [] };
const event = { id: 'e1', at: '2026-01-15T12:00:00Z', action: 'fixture.action', success: true };

for (const list of [
  { path: '/m/hosts', api: '**/api/hosts', full: [host] as unknown, none: [] as unknown, entry: 'fixture-a', empty: 'No hosts yet.', filter: 'No hosts match.' },
  { path: '/m/vms', api: '**/api/vms', full: [vm], none: [], entry: 'fixture-vm', empty: 'No VMs yet.', filter: 'No VMs match.' },
  { path: '/m/activity', api: /\/api\/audit\?/, full: { events: [event], total: 1 }, none: { events: [], total: 0 }, entry: 'fixture.action', empty: 'No audit events yet.', filter: null },
]) {
  const claims = /^(No (hosts|VMs|audit events) (yet|match)\.|Most recent 0 of 0 events\.)$/;

  test(`${list.path}: failed, slow and empty lists differ`, async ({ page }) => {
    await loginAsAdmin(page);
    const api = await mockGet(page, list.api, list.none);
    api.status = 503;
    await page.goto(list.path);
    if (list.path !== '/m/activity') {
      await expect(page.getByRole('alert')).toHaveText(list.path === '/m/hosts' ? 'Failed to load hosts.' : 'Failed to load VMs.');
      await expect(page.getByRole('button', { name: 'Retry' })).toBeEnabled();
    } else {
      await expect(page.getByText(/^Failed to load .* Refresh the page to retry\.$/)).toBeVisible();
    }
    await expect(page.getByText('Unavailable', { exact: true })).toBeVisible();
    await expect(page.getByText(claims)).toHaveCount(0);

    api.status = 200;
    const release = holdAnswers(api);
    try {
      if (list.path !== '/m/activity') await page.getByRole('button', { name: 'Retry' }).click();
      else await page.reload();
      await expect(page.getByText(/^Loading/).first()).toBeVisible();
      await expect(page.getByText(claims)).toHaveCount(0);
    } finally { release(); }
    await expect(page.getByText(list.empty, { exact: true })).toBeVisible();
  });

  test(`${list.path}: a failed refresh keeps the last known list`, async ({ page }) => {
    await page.clock.install();
    await loginAsAdmin(page);
    const api = await mockGet(page, list.api, list.full);
    await page.goto(list.path);
    await expect(page.getByText(list.entry, { exact: true })).toBeVisible();
    api.status = 503;
    await refreshQueries(page);
    await expect(page.getByText(/^Failed to load .* Showing the last known/)).toBeVisible();
    await expect(page.getByText(list.entry, { exact: true })).toBeVisible();
    if (list.filter) {
      await page.locator('.m-search').fill('nothing like it');
      await expect(page.getByText(list.filter, { exact: true })).toBeVisible();
    }
  });
}

test('paused and crashed VMs are not counted as stopped', async ({ page }) => {
  await loginAsAdmin(page);
  const vms = ['running', 'stopped', 'paused', 'crashed'].map((state, i) =>
    ({ ...vm, state, name: `fixture-${state}`, uuid: vm.uuid.replace(/^1/, String(i + 1)) }));
  await mockGet(page, '**/api/hosts', [host]);
  await mockGet(page, '**/api/vms', vms);
  const states = '1 stopped · 1 paused · 1 crashed';
  await page.goto('/');
  await expect(page.getByText(states, { exact: true })).toHaveCount(2); // all hosts, and the card of this one
  await page.goto('/m');
  await expect(page.getByText(states, { exact: true })).toBeVisible();
  await page.goto('/m/vms');
  await page.getByRole('button', { name: 'stopped', exact: true }).click();
  await expect(page.locator('.m-card-title')).toHaveText(['fixture-stopped']);
});

test('/m: counts are unknown until they are loaded', async ({ page }) => {
  await loginAsAdmin(page);
  const apis = [await mockGet(page, '**/api/hosts', [host]), await mockGet(page, '**/api/vms', [vm]), await mockGet(page, '**/api/migrations', [])];
  for (const api of apis) api.status = 503;
  await page.goto('/m');
  await expect(page.getByText('unavailable', { exact: true })).toHaveCount(4);
  await expect(page.locator('.m-stat-value')).toHaveText(['—', '—', '—', '—']);
  await expect(page.getByText('No migrations yet.')).toHaveCount(0);
  for (const api of apis) api.status = 200;
  await page.reload();
  await expect(page.locator('.m-stat-value')).toHaveText(['1/1', '0/1', '0', '1']);
  await expect(page.getByText('No migrations yet.')).toBeVisible();
});

test('/m: a page that stops rendering says so', async ({ page }) => {
  await loginAsAdmin(page);
  await mockGet(page, '**/api/vms', { synthetic: 'not a list' });
  await page.goto('/m/vms');
  await expect(page.getByRole('alert')).toContainText('Something went wrong on this page.');
});

test('/m: a Viewer gets only the tabs they may open', async ({ page, browser }) => {
  await loginAsAdmin(page);
  await expect(page.getByRole('link', { name: 'Hosts' }).first()).toBeVisible();
  const username = 'fixture-phone-viewer';
  const created = await page.request.post('/api/users', {
    data: { username, password: 'synthetic-password', role_ids: ['role_viewer'], enabled: true } });
  expect(created.ok(), await created.text()).toBe(true);
  const context = await browser.newContext();
  try {
    const phone = await context.newPage();
    await phone.goto('/m');
    await phone.locator('#login-username').fill(username);
    await phone.locator('#login-password').fill('synthetic-password');
    await phone.getByRole('button', { name: 'Sign In' }).click();
    const tabs = phone.getByRole('navigation', { name: 'Primary navigation' }).getByRole('link');
    await expect(tabs).toHaveText([/Overview/, /Hosts/, /VMs/]);
    // Their migrations are listed, without a way to the audit log.
    await expect(phone.locator('.m-stat')).toHaveCount(4);
    await expect(phone.locator('a[href="/m/activity"]')).toHaveCount(0);
    await phone.setViewportSize({ width: 390, height: 844 });
    const audit = await context.request.get('/api/audit?offset=0&limit=50');
    expect(audit.status()).toBe(403);
    await phone.goto('/m/activity');
    const activity = phone.getByTestId('mobile-activity');
    await expect(activity.getByRole('alert')).toHaveText('You do not have permission to view Activity.');
    await expect(activity.locator('.m-card')).toHaveCount(0);
    await expect(activity.getByText(/Refresh the page/)).toHaveCount(0);
    const back = activity.getByRole('link', { name: 'Back to Overview' });
    await back.focus();
    await phone.keyboard.press('Enter');
    await expect(phone).toHaveURL(/\/m$/);
    await expect(phone.locator('.m-stat')).toHaveCount(4);
  } finally { await context.close(); }

  await page.goto('/m');
  await expect(page.getByRole('navigation', { name: 'Primary navigation' }).getByRole('link')).toHaveText([/Overview/, /Hosts/, /VMs/, /Activity/]);
});

test('/m/activity: a permission refusal replaces the cached feed', async ({ page }) => {
  await page.clock.install();
  await loginAsAdmin(page);
  const api = await mockGet(page, /\/api\/audit\?/, { events: [event], total: 1 });
  await page.goto('/m/activity');
  await expect(page.getByText(event.action, { exact: true })).toBeVisible();
  api.status = 403;
  await refreshQueries(page);
  await expect(page.getByRole('alert')).toHaveText('You do not have permission to view Activity.');
  await expect(page.getByText(event.action, { exact: true })).toHaveCount(0);
  await expect(page.getByText(/Showing the last known/)).toHaveCount(0);
});
