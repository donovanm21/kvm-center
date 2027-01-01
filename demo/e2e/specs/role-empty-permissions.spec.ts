import { test, expect } from '@playwright/test';
import { loginAsAdmin } from './_helpers';

test('Roles stays usable after creating a role without a permission list', async ({ page }) => {
  await loginAsAdmin(page);
  const name = 'No permissions ' + Date.now();
  const created = await page.request.post('/api/roles', { data: { name } });
  expect(created.ok()).toBe(true);
  const { id } = await created.json();
  try {
    await page.goto('/settings/roles');
    const row = page.getByRole('row').filter({ hasText: name });
    await expect(row.getByRole('cell').nth(2)).toHaveText('none');
    await expect(page.getByRole('row').filter({ hasText: 'built-in' }).first()).toBeVisible();
    await row.getByRole('button', { name: 'Edit' }).click();
    await expect(page.getByRole('checkbox').first()).toBeVisible();
    await expect(page.getByRole('checkbox', { checked: true })).toHaveCount(0);
  } finally {
    expect((await page.request.delete('/api/roles/' + encodeURIComponent(id))).ok()).toBe(true);
  }
});
