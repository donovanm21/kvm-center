import { test, expect, type Page } from '@playwright/test';
import { loginAsAdmin } from './_helpers';

// The agent takes the file and its name from the multipart field `file`, so
// that is what the page must send. All storage requests are intercepted.

const HOST = 'fixture-host';
const POOL = '/fixture/pool';

async function openPool(page: Page, answer: { status: number; json: object }) {
  const uploads: { path: string | null; type: string; body: string }[] = [];
  await page.route('**/api/storage', route => route.fulfill({ json: [{
    host_id: HOST, name: 'fixture-pool', pool_type: 'dir', state: 'running', path: POOL,
    capacity_gb: 100, allocation_gb: 10, available_gb: 90,
  }] }));
  await page.route(/\/api\/storage\/browse\?/, route => route.fulfill({ json: { path: POOL, entries: [] } }));
  await page.route(/\/api\/storage\/upload\?/, async route => {
    const request = route.request();
    uploads.push({
      path: new URL(request.url()).searchParams.get('path'),
      type: (await request.headerValue('content-type')) ?? '',
      body: request.postDataBuffer()?.toString('latin1') ?? '',
    });
    await route.fulfill(answer);
  });
  await loginAsAdmin(page);
  await page.goto('/storage');
  await page.getByRole('button', { name: 'Browse' }).click();
  const chooser = page.waitForEvent('filechooser');
  await page.getByRole('button', { name: 'Upload File' }).click();
  await (await chooser).setFiles({ name: 'install.iso', mimeType: 'application/octet-stream', buffer: Buffer.from('fixture bytes') });
  await expect.poll(() => uploads.length).toBe(1);
  return uploads[0];
}

test('an upload is sent as the multipart form the agent reads', async ({ page }) => {
  const upload = await openPool(page, { status: 200, json: { success: true } });
  expect(upload.path).toBe(POOL);
  expect(upload.type).toMatch(/^multipart\/form-data; boundary=/);
  expect(upload.body).toContain('name="file"; filename="install.iso"');
  await expect(page.getByText('Uploaded install.iso')).toBeVisible();
});

test('a refused upload shows the reason', async ({ page }) => {
  await openPool(page, { status: 409, json: { error: 'install.iso already exists; delete it first or rename your file' } });
  await expect(page.getByText('Upload failed: install.iso already exists; delete it first or rename your file')).toBeVisible();
  await expect(page.getByText('Uploaded install.iso')).toHaveCount(0);
});
