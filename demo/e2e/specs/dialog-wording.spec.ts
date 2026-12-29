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
