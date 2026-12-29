import { test, expect } from '@playwright/test';
import { ADMIN_PASSWORD, ADMIN_USERNAME } from './_helpers';
import { mockGet } from './_queries';

// Enabled identity providers can be used from the login page, and it says why
// such a sign-in failed (issue #221).

test('the login page offers the enabled providers', async ({ page }) => {
  await mockGet(page, '**/api/auth/providers', [
    { id: 'idp_a&b', name: 'Fixture Cloud', kind: 'google' },
    { id: 'idp_2', name: 'Fixture SAML', kind: 'saml' },
  ]);
  await page.goto('/login');
  await expect(page.getByRole('link', { name: 'Sign in with Fixture SAML' })).toHaveAttribute('href', '/api/auth/saml/start?provider=idp_2');
  const started = page.waitForRequest('**/api/auth/oidc/start?*');
  await page.getByRole('link', { name: 'Sign in with Fixture Cloud' }).click();
  expect(new URL((await started).url()).searchParams.get('provider')).toBe('idp_a&b');
});

test('the login page shows why a provider sign-in failed', async ({ page }) => {
  await page.goto('/?oidc_error=' + encodeURIComponent('account is disabled <b>now</b>'));
  const message = page.getByText('Sign-in at the identity provider failed: account is disabled <b>now</b>');
  await expect(message).toBeVisible();
  await expect(page).toHaveURL(/\/$/);
  await page.locator('#login-username').fill(ADMIN_USERNAME);
  await page.locator('#login-password').fill(ADMIN_PASSWORD);
  await page.getByRole('button', { name: 'Sign In', exact: true }).click();
  await expect(page.getByRole('link', { name: /dashboard/i })).toBeVisible();
});

test('password sign-in needs no provider list', async ({ page }) => {
  const providers = await mockGet(page, '**/api/auth/providers', []);
  providers.status = 503;
  await page.goto('/login');
  await expect(page.getByRole('button', { name: 'Sign In', exact: true })).toBeVisible();
  await expect(page.getByRole('link', { name: /^Sign in with/ })).toHaveCount(0);
});
