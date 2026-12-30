import { test, expect } from '@playwright/test';
import { loginAsAdmin } from './_helpers';

// A path that does not begin with a move command is not drawn, and the browser
// only says so on its console: the tray of the Deploy icon was missing.
test('every icon is drawn completely', async ({ page }) => {
  await loginAsAdmin(page);
  for (const path of ['/', '/hosts', '/vms', '/settings/general']) {
    await page.goto(path);
    await page.getByRole('link', { name: /dashboard/i }).waitFor({ state: 'visible' });
    const undrawn = await page
      .locator('svg path')
      .evaluateAll((paths) => paths.map((p) => p.getAttribute('d') ?? '').filter((d) => !/^\s*[Mm]/.test(d)));
    expect(undrawn, path).toEqual([]);
  }
});
