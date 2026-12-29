import { test, expect } from '@playwright/test';
import { loginAsAdmin } from './_helpers';
import { mockGet } from './_queries';

// Buttons, messages and commands must say what they do and work as shown.

test('the dialog to cancel a migration does not offer to delete something', async ({ page }) => {
  await loginAsAdmin(page);
  await mockGet(page, '**/api/migrations', [{
    id: 'm1', vm_name: 'vm.fixture', source_host: 'src.fixture', dest_host: 'dst.fixture',
    status: 'running', phase: 'copy', progress: 10, started_at: Math.floor(Date.now() / 1000),
  }]);
  let cancelled = 0;
  await page.route('**/api/migrations/cancel?*', route => { cancelled++; return route.fulfill({ json: {} }); });
  await page.goto('/');
  await page.getByTitle(/active migration/).click();
  const cancel = page.getByRole('button', { name: 'Cancel', exact: true });
  await cancel.click();
  const dialog = page.getByRole('dialog').filter({ hasText: 'Cancel migration?' });
  await expect(dialog.getByRole('button')).toHaveText(['Keep running', 'Cancel migration']);
  await dialog.getByRole('button', { name: 'Keep running' }).click();
  expect(cancelled).toBe(0);
  await cancel.click();
  await dialog.getByRole('button', { name: 'Cancel migration' }).click();
  await expect.poll(() => cancelled).toBe(1);
});

test('a new token can be copied over plain HTTP, and a failed copy is reported', async ({ page }) => {
  // Browsers have no navigator.clipboard there.
  await page.addInitScript(() => Object.defineProperty(navigator, 'clipboard', { value: undefined }));
  await loginAsAdmin(page);
  await page.route('**/api/ca/enroll', route => route.fulfill({ json: { enroll_token: 'enroll_fixture', expires_in: 600 } }));
  await mockGet(page, '**/api/tls/status', { enabled: true });
  await page.goto('/settings/tls');
  const host = page.getByPlaceholder(/hv|host/i).first();
  await host.fill('host.fixture');
  await page.getByRole('button', { name: /enroll|token/i }).first().click();
  const copy = page.getByRole('button', { name: 'Copy', exact: true });
  await copy.click();
  await expect(page.getByText('Token copied')).toBeVisible();
  await host.fill('');
  await host.press('ControlOrMeta+V');
  await expect(host).toHaveValue('enroll_fixture');

  await page.evaluate(() => { document.execCommand = () => false; });
  await copy.click();
  await expect(page.getByText(/^The browser did not allow the copy/)).toBeVisible();
});

test('a refused certificate shows the message of the server', async ({ page }) => {
  await loginAsAdmin(page);
  await mockGet(page, '**/api/tls/status', { enabled: true });
  await page.route('**/api/tls/upload', route => route.fulfill({ status: 400, json: { error: 'key does not match' } }));
  await page.goto('/settings/tls');
  const pem = { name: 'x.pem', mimeType: 'text/plain', buffer: Buffer.from('fixture') };
  await page.locator('input[type=file]').nth(0).setInputFiles(pem);
  await page.locator('input[type=file]').nth(1).setInputFiles(pem);
  await page.getByRole('button', { name: /upload|install/i }).first().click();
  await expect(page.getByText('key does not match', { exact: true })).toBeVisible();
});

test('the commands on the deployment page send the token that the server wants', async ({ page }) => {
  await loginAsAdmin(page);
  await page.goto('/deployment');
  const commands = page.locator('pre', { hasText: '/api/hosts' });
  await expect(commands).toContainText(/-H "Authorization: Bearer \$TOKEN" \S+\/api\/hosts/);
  await expect(commands).toContainText(/-H "Authorization: Bearer \$TOKEN" \S+\/api\/vms/);
});

test('dialogs that shut a VM down say what happens to a guest that does not react', async ({ page }) => {
  const warning = /its power is cut and unsaved data in it is lost/, uuid = '11111111-1111-4111-8111-111111111111';
  await loginAsAdmin(page);
  await page.route('**/api/hosts', async route => {
    const [base] = await (await route.fetch()).json();
    const host = { ...base, status: 'online', cpu_count: 4, mem_total_mb: 8192, mem_free_mb: 8192, maintenance_mode: false, last_seen: new Date().toISOString() };
    await route.fulfill({ json: [{ ...host, id: 'fixture-a' }, { ...host, id: 'fixture-b', ip: '192.0.2.21' }] });
  });
  await mockGet(page, '**/api/migrations', []);
  const vms = await mockGet(page, '**/api/vms', [{ uuid, name: 'fixture-vm', host_id: 'fixture-a', state: 'running', guest_agent: false, cpu_count: 1, cpu_usage: 0,
    mem_total_mb: 1024, mem_usage_mb: 0, disk_total_gb: 1, disk_usage_gb: 0, snapshot_count: 0, networks: [], disks: [], tags: [], boot_dev: 'hd', cpu_mode: 'host-model', video_model: 'virtio' }]);
  let answer: object = { success: true, message: 'saved', requires_reboot: true };
  await page.route('**/api/command', route => route.fulfill({ json: answer }));
  const dialog = page.getByRole('dialog');
  const raise = async () => {
    await page.goto(`/vms/${uuid}/hardware`);
    await page.getByRole('button', { name: 'Edit resources' }).click();
    await dialog.locator('select').first().selectOption('2');
    await dialog.getByRole('button', { name: 'Apply' }).click();
  };
  await raise();
  await expect(dialog.getByRole('button', { name: 'Restart now' })).toBeVisible();
  await expect(dialog).toContainText(warning);
  answer = { success: false, message: "cannot raise the VM's vCPU cap while it's running" };
  await raise();
  await expect(dialog.getByRole('button', { name: /raise cap/ })).toBeVisible();
  await expect(dialog).toContainText(warning);
  const migrate = async () => {
    await page.goto(`/vms/${uuid}`);
    await page.getByRole('button', { name: /^Actions/ }).click();
    await page.getByRole('menuitem', { name: /Migrate/ }).click();
    await expect(dialog).toContainText('Offline migration:');
  };
  await migrate();
  await expect(dialog).toContainText(warning);
  vms.json = [{ ...(vms.json as object[])[0], state: 'stopped' }];
  await migrate();
  await expect(dialog).not.toContainText(warning);
});
