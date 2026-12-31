import { expect, test } from './_test';
import { gotoSidebar, loginAsAdmin } from './_helpers';

const revision = '0123456789abcdef0123456789abcdef01234567';

test('host readers can inspect the reported build without permission to update it', async ({ page }) => {
  await page.route('**/api/auth/me', async route => {
    const response = await route.fetch();
    await route.fulfill({ response, json: { ...await response.json(), permissions: ['host.view'] } });
  });
  await loginAsAdmin(page);
  const [host] = await (await page.request.get('/api/hosts')).json();
  host.agent_version = 'v1.2.3';
  host.agent_revision = revision;
  await page.route('**/api/hosts', route => route.fulfill({ json: [host] }));
  await page.goto('/hosts/' + encodeURIComponent(host.id));
  await expect(page.getByRole('button', { name: 'Update agent' })).toBeDisabled();
  await expect(page.getByText('Last reported agent v1.2.3')).toBeVisible();
  await page.getByText('Revision ' + revision.slice(0, 12)).press('Enter');
  await expect(page.getByText(revision, { exact: true })).toBeVisible();

  delete host.agent_revision;
  await page.reload();
  await expect(page.getByText('Revision unavailable')).toBeVisible();
  await expect(page.getByText(revision, { exact: true })).toHaveCount(0);
});

test('System Health distinguishes builds sharing the same version', async ({ page }) => {
  await loginAsAdmin(page);
  await page.route('**/api/admin/system-health', async route => {
    const response = await route.fetch();
    const health = await response.json();
    const host = { ...health.host_breakdown[0], agent_version: 'v1.2.3', outdated: false };
    health.host_breakdown = [
      { ...host, id: 'rack-a', agent_revision: revision },
      { ...host, id: 'rack-b', agent_revision: undefined },
    ];
    await route.fulfill({ response, json: health });
  });
  await gotoSidebar(page, /system health/i);
  const row = page.getByRole('row').filter({ hasText: 'rack-a' });
  await expect(row).toContainText('v1.2.3');
  await row.getByText('Revision ' + revision.slice(0, 12)).click();
  await expect(row.getByText(revision, { exact: true })).toBeVisible();
  await expect(row).not.toContainText('outdated');
  await expect(page.getByRole('row').filter({ hasText: 'rack-b' })).toContainText('Revision unavailable');
});
