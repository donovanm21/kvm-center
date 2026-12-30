import { test, expect } from '@playwright/test';
import { loginAsAdmin } from './_helpers';
import { holdAnswers, mockGet, refreshQueries } from './_queries';

// The Metrics and Notifications forms must report a failed load instead of
// loading forever, and keep unsaved edits (issue #136).

for (const tab of [
  { path: '/settings/metrics', api: '**/api/settings/metrics', save: 'Save settings', field: 'https://influx.example.com:8086',
    json: { enabled: true, url: 'https://influx.fixture' }, test: 'Send test sample',
    newer: { enabled: true, url: 'https://influx.fixture', last_write_at: 'newer.fixture' } },
  { path: '/settings/notifications', api: '**/api/settings/notifications', save: 'Save settings', field: 'smtp.example.com',
    json: { config: { channels: [{ id: 'c1', name: 'one', kind: 'email', enabled: true }], event_types: {}, smtp_host: 'smtp.fixture' }, all_types: ['host.offline'] },
    test: 'Send test',
    newer: { config: { channels: [{ id: 'c1', name: 'one', kind: 'email', enabled: true, last_send_at: 'newer.fixture' }], event_types: {}, smtp_host: 'smtp.fixture' }, all_types: ['host.offline'] } },
]) {
  test(`${tab.path} reports a failed load and recovers`, async ({ page }) => {
    await loginAsAdmin(page);
    const settings = await mockGet(page, tab.api, tab.json);
    settings.status = 503;
    await page.goto(tab.path);
    await expect(page.getByText(/^Failed to load: .* Refresh the page to retry\.$/)).toBeVisible();
    await expect(page.getByRole('button', { name: tab.save })).toHaveCount(0);

    settings.status = 200;
    const release = holdAnswers(settings);
    try {
      await page.reload();
      await expect(page.getByText('Loading…', { exact: true })).toBeVisible();
      await expect(page.getByRole('button', { name: tab.save })).toHaveCount(0);
    } finally { release(); }
    await expect(page.getByRole('button', { name: tab.save })).toBeVisible();
    await expect(page.getByText(/^Failed to load/)).toHaveCount(0);
  });

  test(`${tab.path} keeps unsaved edits when a refresh fails`, async ({ page }) => {
    await page.clock.install();
    await loginAsAdmin(page);
    const settings = await mockGet(page, tab.api, tab.json);
    await page.goto(tab.path);
    const field = page.getByPlaceholder(tab.field, { exact: true });
    await field.fill('unsaved.fixture');
    settings.status = 503;
    await refreshQueries(page);
    await expect(page.getByText(/^Could not refresh these settings/)).toBeVisible();
    await expect(field).toHaveValue('unsaved.fixture');
    settings.status = 200;
    await refreshQueries(page);
    await expect(page.getByText(/^Could not refresh these settings/)).toHaveCount(0);
    await expect(field).toHaveValue('unsaved.fixture');

    // The result of a test or of the last delivery arrives with a refresh.
    settings.json = tab.newer;
    await refreshQueries(page);
    await expect(page.getByText(/newer\.fixture/)).toBeVisible();
    await expect(field).toHaveValue('unsaved.fixture');
    // A test uses the saved settings, not these.
    await expect(page.getByRole('button', { name: tab.test }).last()).toBeDisabled();

    let sent = '';
    await page.route(tab.api, route => {
      sent = route.request().postData() ?? '';
      settings.json = tab.json;
      return route.fulfill({ json: {} });
    }, { times: 1 });
    await page.getByRole('button', { name: tab.save }).click();
    await expect.poll(() => sent).toContain('unsaved.fixture');
    await expect(field).not.toHaveValue('unsaved.fixture'); // what the server answers now
    await expect(page.getByRole('button', { name: tab.test }).last()).toBeEnabled();
  });
}

test('the backup schedule keeps unsaved edits and never shows defaults for a failed load', async ({ page }) => {
  await page.clock.install();
  await loginAsAdmin(page);
  const saved = { enabled: true, every_hours: 12, dest_path: '/backups.fixture', retain_count: 3 };
  const schedule = await mockGet(page, '**/api/admin/backup/schedule', saved);
  schedule.status = 503;
  await page.goto('/settings/backup');
  await page.clock.runFor(2000);
  await expect(page.getByText(/^Failed to load: /)).toBeVisible();
  await expect(page.getByRole('button', { name: 'Save schedule' })).toHaveCount(0);

  schedule.status = 200;
  await page.reload();
  const path = page.getByLabel('Destination path');
  await expect(path).toHaveValue('/backups.fixture');
  await path.fill('/unsaved.fixture');
  schedule.json = { ...saved, last_run_at: '2026-01-02T03:04:05Z' };
  await refreshQueries(page);
  await expect(page.getByText('Last run')).toBeVisible();
  await expect(path).toHaveValue('/unsaved.fixture');
});

test('a copy of the database does not go to the data file of the server', async ({ page }) => {
  await loginAsAdmin(page);
  await page.goto('/settings/database');
  await page.getByLabel('Target backend').selectOption('json');
  await expect(page.getByLabel('Path (on server host)')).toHaveValue('/var/lib/kvm-center/data-copy.json');
  await expect(page.getByText(/^To change from MongoDB to JSON/)).toContainText('data.json.backend');
});

test('open forms stay when a refresh fails', async ({ page }) => {
  await page.clock.install();
  await loginAsAdmin(page);
  const notice = page.getByText(/^Could not refresh/);

  const database = await mockGet(page, '**/api/settings/database', { type: 'json', endpoint: 'fixture', healthy: true });
  await page.goto('/settings/database');
  const uri = page.getByPlaceholder(/^mongodb:/).first();
  await uri.fill('mongodb://unsaved.fixture');
  database.status = 503;
  await refreshQueries(page);
  await expect(notice).toBeVisible();
  await expect(uri).toHaveValue('mongodb://unsaved.fixture');

  const tls = await mockGet(page, '**/api/tls/status', { enabled: true, subject: 'CN=fixture', days_until_expiry: 90 });
  await page.goto('/settings/tls');
  const cert = page.locator('input[type=file]').first();
  await cert.setInputFiles({ name: 'cert.pem', mimeType: 'text/plain', buffer: Buffer.from('fixture') });
  tls.status = 503;
  await refreshQueries(page);
  await expect(notice).toBeVisible();
  expect(await cert.evaluate((el: HTMLInputElement) => el.files?.length)).toBe(1);

  const policies = await mockGet(page, '**/api/snapshot-policies', []);
  await page.goto('/snapshots/policies');
  await page.getByRole('button', { name: '+ New policy' }).click();
  const name = page.getByPlaceholder('e.g. Daily production snapshots');
  await name.fill('unsaved.fixture');
  policies.status = 503;
  await refreshQueries(page);
  await expect(notice).toBeVisible();
  await expect(name).toHaveValue('unsaved.fixture');
});

test('the log shipping panel reports a failed load instead of disappearing', async ({ page }) => {
  await loginAsAdmin(page);
  const shipping = await mockGet(page, '**/api/settings/audit-shipping', { enabled: false });
  shipping.status = 503;
  await page.goto('/settings/audit');
  const panel = page.locator('.panel', { hasText: 'External log shipping' });
  await expect(panel.getByText(/^Failed to load: /)).toBeVisible();
  await expect(panel.getByRole('checkbox')).toHaveCount(0);
  shipping.status = 200;
  const release = holdAnswers(shipping);
  try {
    await page.reload();
    await expect(panel.getByText('Loading…', { exact: true })).toBeVisible();
  } finally { release(); }
  await expect(panel.getByRole('checkbox', { name: 'Enable shipping' })).toBeVisible();
});

test('the Discord Gateway panel reports a failed load and recovers by itself', async ({ page }) => {
  await loginAsAdmin(page);
  await mockGet(page, '**/api/settings/notifications', { config: { channels: [], event_types: {} }, all_types: [] });
  const gateway = await mockGet(page, '**/api/settings/discord-gateway', { enabled: false, status: 'disabled' });
  gateway.status = 503;
  await page.goto('/settings/notifications');
  await expect(page.getByText(/^Discord Gateway settings failed to load: /)).toBeVisible();
  gateway.status = 200;
  await expect(page.getByText(/^Discord Gateway settings failed to load: /)).toHaveCount(0);
});
