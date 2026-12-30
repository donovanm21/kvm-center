import type { Page } from '@playwright/test';
import { test, expect } from './_test';
import { loginAsAdmin } from './_helpers';
import { mockGet } from './_queries';

// Faults of single fields and dialogs. Everything here is synthetic; nothing reaches an agent.

const uuid = '11111111-1111-4111-8111-111111111111';
async function vmPage(page: Page) {
  await loginAsAdmin(page);
  await page.route('**/api/hosts', async route => {
    const [base] = await (await route.fetch()).json();
    await route.fulfill({ json: [{ ...base, id: 'fixture-a', status: 'online', cpu_count: 4, mem_total_mb: 8192, last_seen: new Date().toISOString() }] });
  });
  await mockGet(page, '**/api/migrations', []);
  await mockGet(page, '**/api/vms', [{ uuid, name: 'fixture-vm', host_id: 'fixture-a', state: 'stopped', guest_agent: false, cpu_count: 2, cpu_usage: 0,
    mem_total_mb: 1024, mem_usage_mb: 0, disk_total_gb: 1, disk_usage_gb: 0, snapshot_count: 0, networks: [], tags: [], boot_dev: 'hd', cpu_mode: 'host-model',
    video_model: 'virtio', disks: [], all_disks: [{ target: 'sda', device: 'cdrom', disk_type: 'raw', bus: 'sata', path: '', capacity_gb: 0, alloc_gb: 0 }] }]);
  const sent: any[] = [], answer = { json: { success: true, message: 'ok' } as object };
  await page.route('**/api/command', route => { sent.push(route.request().postDataJSON()); return route.fulfill({ json: answer.json }); });
  await page.goto(`/vms/${uuid}/hardware`);
  return { sent, answer };
}

test('a number can be deleted and typed again', async ({ page }) => {
  const { sent } = await vmPage(page);
  await page.getByRole('button', { name: 'Edit resources' }).click();
  const dialog = page.getByRole('dialog');
  const memory = dialog.getByRole('spinbutton', { name: 'Memory (MB)' });
  await memory.press('End');
  for (let i = 0; i < 4; i++) await memory.press('Backspace');
  await expect(memory).toHaveValue('');
  await memory.pressSequentially('2048');
  await expect(memory).toHaveValue('2048');
  for (const name of ['vCPUs', 'Boot device', 'CPU mode', 'Video adapter']) await expect(dialog.getByRole('combobox', { name })).toBeVisible();
  await dialog.getByRole('button', { name: 'Apply' }).click();
  await expect.poll(() => sent.map(s => s.params)).toEqual([{ mem_mb: '2048' }]);
});

test('an empty number field takes its smallest value when it is left', async ({ page }) => {
  await vmPage(page);
  await page.getByRole('button', { name: 'Edit resources' }).click();
  const memory = page.getByRole('dialog').getByRole('spinbutton', { name: 'Memory (MB)' });
  await memory.fill('');
  await memory.blur();
  await expect(memory).toHaveValue('128');
  await memory.fill('999999');
  await memory.blur();
  await expect(memory).toHaveValue('8192');
});

test('the dialog for an ISO stays open when the host refuses the file', async ({ page }) => {
  const { sent, answer } = await vmPage(page);
  answer.json = { success: false, message: 'no such file' };
  await page.getByRole('button', { name: 'Insert', exact: true }).click();
  const dialog = page.getByRole('dialog'), file = dialog.getByRole('textbox', { name: 'ISO file' });
  await file.fill('/var/lib/libvirt/images/fixtrue.iso');
  await dialog.getByRole('button', { name: 'Insert' }).click();
  await expect(page.getByText(/no such file/)).toBeVisible();
  await expect(file).toHaveValue('/var/lib/libvirt/images/fixtrue.iso');
  answer.json = { success: true, message: 'ok' };
  await file.fill('/var/lib/libvirt/images/fixture.iso');
  await dialog.getByRole('button', { name: 'Insert' }).click();
  await expect(dialog).toHaveCount(0);
  expect(sent.map(s => s.params.path)).toEqual(['/var/lib/libvirt/images/fixtrue.iso', '/var/lib/libvirt/images/fixture.iso']);
});

// Deletes the number in a field, types another one and reads what stands there.
async function retype(field: import('@playwright/test').Locator, value: string) {
  await field.press('End');
  for (let i = 0; i < 5; i++) await field.press('Backspace');
  await field.pressSequentially(value);
  await expect(field).toHaveValue(value);
}

test('the numbers of a snapshot policy and of the settings can be typed anew', async ({ page }) => {
  await loginAsAdmin(page);
  await mockGet(page, '**/api/snapshot-policies', []);
  await page.goto('/snapshots/policies');
  await page.getByRole('button', { name: /New policy/ }).click();
  const dialog = page.getByRole('dialog');
  await retype(dialog.getByRole('spinbutton', { name: 'Interval in minutes' }), '30');
  await retype(dialog.getByRole('spinbutton', { name: /Retention/ }), '5');

  await mockGet(page, '**/api/settings/audit-shipping', { enabled: true, type: 'syslog', endpoint: 'udp://127.0.0.1:9', batch_size: 50, flush_seconds: 10, syslog_facility: 0 });
  await page.goto('/settings/audit');
  const facility = page.getByRole('spinbutton', { name: 'Syslog facility (1-23)' });
  await expect(facility).toHaveValue('1');
  await retype(facility, '16');
  await retype(page.getByRole('spinbutton', { name: 'Batch size (events)' }), '200');
  await retype(page.getByRole('spinbutton', { name: 'Flush interval (seconds)' }), '30');

  await page.goto('/settings/notifications');
  await retype(page.getByRole('spinbutton', { name: 'SMTP port' }), '25');
});

test('a refusal in plain text is shown, the error page of a proxy is not', async ({ page }) => {
  await vmPage(page);
  const answer = { status: 409, contentType: 'text/plain', body: 'target binding failed: synthetic\n' };
  await page.route('**/api/command', route => route.fulfill(answer));
  const insert = async () => {
    await page.getByRole('button', { name: 'Insert', exact: true }).click();
    const dialog = page.getByRole('dialog');
    await dialog.getByRole('textbox', { name: 'ISO file' }).fill('/var/lib/libvirt/images/fixture.iso');
    await dialog.getByRole('button', { name: 'Insert' }).click();
  };
  await insert();
  await expect(page.getByText('CHANGE_MEDIA failed: target binding failed: synthetic')).toBeVisible();
  await page.keyboard.press('Escape');
  Object.assign(answer, { status: 502, contentType: 'text/html', body: '<html><body>Bad Gateway</body></html>' });
  await insert();
  await expect(page.getByText(/CHANGE_MEDIA failed: HTTP 502/)).toBeVisible();
});

test('a sign-in code can be pasted as "123 456"', async ({ page }) => {
  const sent: any[] = [];
  await page.route('**/api/auth/login', route => {
    sent.push(route.request().postDataJSON());
    return route.fulfill({ status: 202, json: { totp_required: true } });
  });
  await page.goto('/login');
  await page.locator('#login-username').fill('fixture');
  await page.locator('#login-password').fill('fixture-password');
  await page.getByRole('button', { name: 'Sign In', exact: true }).click();
  const code = page.getByLabel('Authentication code');
  await code.fill('123 456');
  await expect(code).toHaveValue('123456');
  await page.getByRole('button', { name: /Verify/ }).click();
  await expect.poll(() => sent.length).toBe(2);
  expect(Object.values(sent[1])).toContain('123456');
});

test('a channel without events of its own shows the defaults, and a change starts from them', async ({ page }) => {
  await loginAsAdmin(page);
  const config = { channels: [{ id: 'c1', kind: 'webhook', name: 'fixture', enabled: true, webhook_url: 'https://192.0.2.1/' }],
    event_types: { 'host.offline': true, 'alarm.fired': true, 'vm.deleted': false } };
  await mockGet(page, '**/api/settings/notifications', { config, all_types: ['alarm.fired', 'host.offline', 'vm.deleted'] });
  const saved: any[] = [];
  await page.route('**/api/settings/notifications', route => {
    if (route.request().method() === 'GET') return route.fallback();
    saved.push(route.request().postDataJSON());
    return route.fulfill({ json: { config } });
  });
  await page.goto('/settings/notifications');
  await page.getByRole('button', { name: /Event routing/ }).click();
  const box = (type: string) => page.getByRole('checkbox', { name: new RegExp(`\\(${type.replace('.', '\\.')}\\)`) }).last();
  await expect(box('host.offline')).toBeChecked();
  await expect(box('vm.deleted')).not.toBeChecked();
  await box('vm.deleted').check();
  await expect(page.getByText('override: 3 events')).toBeVisible();
  await page.getByRole('button', { name: 'Save settings' }).click();
  await expect.poll(() => saved.length).toBe(1);
  expect(saved[0].channels[0].event_types).toEqual({ 'host.offline': true, 'alarm.fired': true, 'vm.deleted': true });
});

test('a backup schedule that never ran does not claim a run', async ({ page }) => {
  await loginAsAdmin(page);
  const never = '0001-01-01T00:00:00Z', next = '2099-01-01T03:00:00Z';
  const schedule = await mockGet(page, '**/api/admin/backup/schedule', { enabled: true, every_hours: 24, dest_path: '/backups', retain_count: 7, last_run_at: never, next_run_at: never });
  await page.goto('/settings/backup');
  await expect(page.getByText('Next run — within a minute')).toBeVisible();
  await expect(page.getByText(/Last run/)).toHaveCount(0);
  schedule.json = { ...schedule.json, last_run_at: '2026-01-01T03:00:00Z', last_run_size_bytes: 5000, next_run_at: next };
  await page.reload();
  await expect(page.getByText(/ok — 5.000 bytes/)).toBeVisible();
  await expect(page.getByText('Next run — ' + await page.evaluate(t => new Date(t).toLocaleString(), next))).toBeVisible();
});

test('a link in the documentation opens in a new tab with Ctrl', async ({ page, context }) => {
  await loginAsAdmin(page);
  await page.goto('/docs/migrations');
  const [tab] = await Promise.all([
    context.waitForEvent('page'),
    page.locator('article.docs-prose a[href^="/docs/"]').first().press('ControlOrMeta+Enter'), // the bar of recent tasks may cover it
  ]);
  await expect(tab).toHaveURL(/\/docs\//);
  await expect(page).toHaveURL(/\/docs\/migrations$/);
});

test('a page that stops rendering reports why to the server', async ({ page }) => {
  await loginAsAdmin(page);
  const answer = page.waitForResponse('**/api/client-error');
  await mockGet(page, '**/api/vms', { synthetic: 'not a list' });
  await page.goto('/vms');
  await expect(page.getByRole('alert')).toContainText('Something went wrong on this page.');
  expect((await answer).status()).toBe(204);
  await expect(page.getByRole('alert')).toContainText('The error has been reported to the server log.');
});
