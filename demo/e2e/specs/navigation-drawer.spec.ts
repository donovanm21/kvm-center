import { test, expect } from '@playwright/test';
import { loginAsAdmin } from './_helpers';

test('switching to desktop dismisses the drawer even after narrowing again', async ({ page }) => {
  await loginAsAdmin(page);
  const toggle = page.getByRole('button', { name: 'Toggle navigation' });
  const backdrop = page.locator('.nav-backdrop');
  const inventory = page.getByRole('button', { name: 'Inventory', exact: true });

  await page.setViewportSize({ width: 1024, height: 768 });
  await toggle.click();
  await expect(backdrop).toBeVisible();
  await expect(inventory).toBeInViewport();

  await page.setViewportSize({ width: 1025, height: 768 });
  await expect(toggle).toBeHidden();
  await expect(backdrop).toBeHidden();
  await inventory.click({ trial: true });

  await page.setViewportSize({ width: 1024, height: 768 });
  await expect(toggle).toBeVisible();
  await expect(backdrop).toBeHidden();
  await toggle.click();
  await expect(backdrop).toBeVisible();
  await expect(inventory).toBeInViewport();
});

for (const width of [390, 1024]) {
  test(`selecting Migrations reveals unfiltered history at ${width}px`, async ({ page }) => {
    await loginAsAdmin(page);
    await page.goto('/migrations?vm_uuid=11111111-1111-4111-8111-111111111111');
    await page.setViewportSize({ width, height: 844 });
    const scope = page.getByText('History for VM', { exact: false });
    await expect(scope).toBeVisible();

    const toggle = page.getByRole('button', { name: 'Toggle navigation' });
    const drawer = page.locator('nav.sidebar');
    await toggle.press('Enter');
    await drawer.getByRole('button', { name: 'Inventory', exact: true }).click();
    const search = drawer.getByRole('searchbox');
    await search.fill('no-such-inventory-object');
    await expect(drawer.getByText('No matches')).toBeVisible();
    await drawer.locator('a[href="/migrations"]').press('Enter');
    await expect(page).toHaveURL(/\/migrations$/);
    await expect(scope).toBeHidden();
    await expect(page.locator('.nav-backdrop')).toBeHidden();

    await toggle.click();
    await expect(search).toHaveValue('no-such-inventory-object');
  });
}
