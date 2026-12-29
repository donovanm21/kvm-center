import { test, expect } from '@playwright/test';
import { loginAsAdmin } from './_helpers';

// Unknown pages below /settings and /snapshots lead to the first tab, like
// unknown top-level pages lead to the dashboard (issue #142).

for (const [unknown, home, content] of [
  ['/settings/unknown', '/settings/general', 'General'],
  ['/settings/users/unknown', '/settings/general', 'General'],
  ['/snapshots/unknown', '/snapshots', 'Inventory'],
  ['/snapshots/vm', '/snapshots', 'Inventory'],
] as const) {
  test(`${unknown} leads to ${home}`, async ({ page }) => {
    await loginAsAdmin(page);
    await page.goto('/hosts');
    await page.goto(unknown);
    const settled = async () => {
      await expect(page).toHaveURL(new RegExp(`${home}$`));
      await expect(page.getByRole('link', { name: content, exact: true })).toHaveAttribute('aria-current', 'page');
    };
    await settled();
    await page.reload();
    await settled();
    await page.goBack();
    await expect(page).toHaveURL(/\/hosts$/);
  });
}
