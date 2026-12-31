import { expect, test } from './_test';
import { loginAsAdminMobile } from './_helpers';
import { hostReports, uuid } from './_vm_reports';

test('mobile compares host reports and keeps navigation inside the mobile shell', async ({ page }) => {
  await loginAsAdminMobile(page);
  const inventory = await hostReports(page);
  inventory.vms[1].name = 'archive-' + 'x'.repeat(100);
  await page.goto('/m/vms/' + uuid);
  const reports = page.getByRole('region', { name: 'VM host reports' });
  await expect(reports.getByRole('listitem')).toHaveCount(2);
  await expect(reports).toContainText(inventory.vms[1].name);
  await expect(reports.locator('time')).toHaveCount(2);
  expect(await reports.evaluate(el => el.scrollWidth <= el.clientWidth && el.getBoundingClientRect().right <= innerWidth)).toBe(true);
  await reports.getByRole('link', { name: 'Rack B #2' }).click();
  await expect(page).toHaveURL(/\/m\/hosts\/Rack%20B%20%232$/);
  expect(inventory.commands).toBe(0);
});
