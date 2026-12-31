import { test, expect } from '@playwright/test';
import { mockGet, holdAnswers } from './_queries';
import { loginAsAdminMobile } from './_helpers';

test('mobile Hosts retries in place and keeps focus, filter and cached results', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  const inventory = (name: string) => [name, 'other'].map((id) => ({
    id, ip: '192.0.2.1', status: 'online', vm_count: 0,
  }));
  await loginAsAdminMobile(page);
  const api = await mockGet(page, '**/api/hosts', inventory('west-1'));
  api.status = 503;
  await page.goto('/m/hosts');
  const hosts = page.getByTestId('mobile-hosts');
  const search = hosts.getByRole('textbox');
  const cards = hosts.locator('.m-card-link');
  await expect(hosts.getByText(/Failed to load hosts/)).toBeVisible();
  await search.fill('west');
  const retry = hosts.getByRole('button', { name: 'Retry' });
  await expect(retry).toBeVisible();
  await expect(hosts.getByRole('alert')).toContainText('Failed to load hosts');
  api.status = 200;
  const resume = holdAnswers(api);
  await retry.focus();
  await page.keyboard.press('Enter');
  try {
    await expect(hosts.getByRole('button')).toBeDisabled();
    await expect(hosts.getByRole('status')).toContainText('Loading');
  } finally {
    resume();
  }
  await expect(cards).toHaveText([/west-1/]);
  const refresh = hosts.getByRole('button', { name: 'Refresh' });
  await expect(refresh).toBeFocused();
  await expect(search).toHaveValue('west');

  api.status = 503;
  await page.keyboard.press('Enter');
  await expect(hosts.getByRole('alert')).toContainText('Showing the last known list');
  await expect(cards).toHaveText([/west-1/]);
  await expect(retry).toBeFocused();
  api.json = inventory('west-2');
  api.status = 200;
  await page.keyboard.press('Enter');
  await expect(cards).toHaveText([/west-2/]);
  await expect(hosts.getByRole('alert')).toHaveCount(0);
  await expect(refresh).toBeFocused();
});
