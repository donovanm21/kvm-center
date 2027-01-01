import { test, expect } from '@playwright/test';
import { loginAsAdmin } from './_helpers';
import { mockGet } from './_queries';

test('Groups lists each role ID once and preserves distinct roles with matching names', async ({ page }) => {
  await loginAsAdmin(page);
  await mockGet(page, '**/api/groups', [
    { id: 'ops', name: 'Operations', role_ids: ['viewer', 'unknown', 'viewer', 'other'] },
  ]);
  await mockGet(page, '**/api/roles', { roles: [
    { id: 'viewer', name: 'Viewer' },
    { id: 'other', name: 'Viewer' },
  ] });

  await page.goto('/settings/groups');
  const row = page.getByRole('row').filter({ hasText: 'Operations' });
  await expect(row.getByRole('cell').nth(2).locator('span')).toHaveText(['Viewer', 'unknown', 'Viewer']);
});

test('Roles lists each permission once in first-seen order', async ({ page }) => {
  await loginAsAdmin(page);
  await mockGet(page, '**/api/roles', { roles: [
    { id: 'ops', name: 'Operators', permissions: ['vm.view', 'admin', 'vm.view'] },
  ] });

  await page.goto('/settings/roles');
  const row = page.getByRole('row').filter({ hasText: 'Operators' });
  await expect(row.getByRole('cell').nth(2).locator('span')).toHaveText(['vm.view', 'admin']);
});
