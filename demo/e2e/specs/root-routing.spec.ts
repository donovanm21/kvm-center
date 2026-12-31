import { test, expect } from '@playwright/test';
import { submitAdminLogin } from './_helpers';

for (const width of [640, 641]) {
  const mobile = width === 640;
  test(`root keeps the ${mobile ? 'mobile' : 'desktop'} shell through login and reload at ${width}px`, async ({ page }) => {
    await page.setViewportSize({ width, height: 844 });
    await page.goto('/');
    const route = mobile ? /\/m$/ : /\/$/;
    const shell = mobile ? page.getByTestId('mobile-shell') : page.getByRole('button', { name: 'Toggle navigation' });
    await expect(page).toHaveURL(route);
    await submitAdminLogin(page);
    await expect(shell).toBeVisible();
    await expect(page).toHaveURL(route);
    await page.reload();
    await expect(shell).toBeVisible();
    await expect(page).toHaveURL(route);
  });
}
