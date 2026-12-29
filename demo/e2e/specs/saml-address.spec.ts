import { test, expect, type Page } from '@playwright/test';
import { loginAsAdmin } from './_helpers';
import { mockGet } from './_queries';

// The SAML form names the address the server really goes by: its Public URL,
// or the current one when an SP entity ID says who it is.
async function openSAMLForm(page: Page, publicURL: string) {
  await loginAsAdmin(page);
  await mockGet(page, '**/api/settings', { public_url: publicURL });
  await page.goto('/settings/providers');
  await page.getByRole('button', { name: '+ Add Provider' }).click();
  const dialog = page.getByRole('dialog');
  await dialog.getByRole('combobox').first().selectOption('saml');
  return dialog;
}

test('SAML metadata URL uses the Public URL', async ({ page }) => {
  const dialog = await openSAMLForm(page, 'https://kvm.fixture.example/');
  await expect(dialog.getByText('https://kvm.fixture.example/api/auth/saml/metadata?provider=', { exact: false })).toBeVisible();
  await expect(dialog.getByRole('alert')).toHaveCount(0);
});

test('SAML form asks for an address when the server has none', async ({ page }) => {
  const dialog = await openSAMLForm(page, '');
  await expect(dialog.getByRole('alert')).toContainText('Public URL');
  await dialog.getByText('Advanced: SP entity ID').click();
  await dialog.locator('div:has(> label:text-is("SP entity ID")) > input').fill('kvm-center');
  await expect(dialog.getByRole('alert')).toHaveCount(0);
  await expect(dialog.getByText(new URL(page.url()).origin + '/api/auth/saml/metadata', { exact: false })).toBeVisible();
});
