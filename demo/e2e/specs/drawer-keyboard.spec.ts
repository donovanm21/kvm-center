import { test, expect, type Page } from '@playwright/test';
import { loginAsAdmin } from './_helpers';

// At phone widths the root route can switch to the mobile shell while
// login settles. Hosts is a desktop route allowed by both permission sets.
async function openHosts(page: Page) {
  await loginAsAdmin(page);
  await page.locator('nav.sidebar a[href="/hosts"]').click();
  await expect(page).toHaveURL(/\/hosts$/);
}

for (const width of [390, 1024]) {
  test(`drawer keeps focus on visible controls and returns it on dismissal at ${width}px`, async ({ page }) => {
    await openHosts(page);
    await page.setViewportSize({ width, height: 844 });
    const toggle = page.getByRole('button', { name: 'Toggle navigation' });
    const drawer = page.locator('nav.sidebar');
    const first = drawer.getByRole('button', { name: 'Inventory', exact: true });
    const last = drawer.getByRole('link').last();
    await toggle.press('Enter');
    await expect(drawer).toBeVisible();
    await last.press('Tab');
    await expect(first).toBeFocused();
    await page.keyboard.press('Shift+Tab');
    await expect(last).toBeFocused();
    await page.keyboard.press('Escape');
    await expect(drawer).toBeHidden();
    await expect(toggle).toBeFocused();
    await expect(toggle).toHaveAttribute('aria-expanded', 'false');

    await page.keyboard.press('Enter');
    await expect(first).toBeFocused();
    await expect(toggle).toHaveAttribute('aria-expanded', 'true');
    await page.locator('.nav-backdrop').click({ position: { x: width - 10, y: 200 } });
    await expect(toggle).toBeFocused();
  });
}

test('drawer wraps between permitted links when Inventory and desktop links are hidden', async ({ page }) => {
  await page.route('**/api/auth/login', async route => {
    const response = await route.fetch();
    await route.fulfill({ response, json: { ...await response.json(), permissions: ['host.view'] } });
  });
  await openHosts(page);
  await page.setViewportSize({ width: 390, height: 844 });
  await page.getByRole('button', { name: 'Toggle navigation' }).press('Enter');
  const drawer = page.locator('nav.sidebar');
  const dashboard = drawer.getByRole('link', { name: 'Dashboard' });
  await expect(dashboard).toBeFocused();
  await page.keyboard.press('Shift+Tab');
  await expect(drawer.getByRole('link', { name: 'Hosts' })).toBeFocused();
  await page.keyboard.press('Tab');
  await expect(dashboard).toBeFocused();
});
