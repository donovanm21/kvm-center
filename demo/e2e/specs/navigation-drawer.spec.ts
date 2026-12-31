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
