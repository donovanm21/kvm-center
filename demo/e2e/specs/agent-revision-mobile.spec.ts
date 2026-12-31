import { expect, test } from './_test';
import { loginAsAdminMobile } from './_helpers';

test('mobile shows the complete reported agent revision within the host card', async ({ page }) => {
  await loginAsAdminMobile(page);
  const [host] = await (await page.request.get('/api/hosts')).json();
  const revision = '0123456789abcdef0123456789abcdef01234567';
  await page.route('**/api/hosts', route => route.fulfill({ json: [{ ...host, agent_revision: revision }] }));
  await page.goto('/m/hosts/' + encodeURIComponent(host.id));
  await page.getByText('Revision ' + revision.slice(0, 12)).click();
  const full = page.getByText(revision, { exact: true });
  await expect(full).toBeVisible();
  expect(await full.evaluate(el => el.scrollWidth <= el.clientWidth && el.getBoundingClientRect().right <= innerWidth)).toBe(true);
});
