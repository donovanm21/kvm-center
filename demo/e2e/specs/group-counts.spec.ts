import { test, expect } from '@playwright/test';
import { loginAsAdmin } from './_helpers';
import { mockGet } from './_queries';

for (const action of ['create', 'update', 'delete'] as const) {
  test(`Groups shows current membership immediately after user ${action}`, async ({ page }) => {
    await loginAsAdmin(page);
    const user = { id: 'sam', username: 'sam', enabled: true, role_ids: [], group_ids: ['ops'] };
    const users = await mockGet(page, '**/api/users', action === 'create' ? [] : [user]);
    const group = { id: 'ops', name: 'Operations', member_count: action === 'create' ? 0 : 1 };
    const groups = await mockGet(page, '**/api/groups', [group]);
    await page.route(action === 'create' ? '**/api/users/new' : '**/api/users/sam', async route => {
      const saved = action === 'delete' ? null : { ...user, ...route.request().postDataJSON() };
      users.json = saved ? [saved] : [];
      groups.json = [{ ...group, member_count: saved?.group_ids.includes('ops') ? 1 : 0 }];
      await route.fulfill({ json: saved ?? {} });
    });

    await page.goto('/settings/users');
    const row = page.getByRole('row').filter({ hasText: 'sam' });
    if (action === 'create') {
      await page.getByRole('button', { name: '+ Add User' }).click();
      await page.getByLabel('Username', { exact: true }).fill('sam');
      await page.getByLabel(/Password \(min/).fill('synthetic-only');
      await page.getByRole('checkbox', { name: 'Operations' }).check();
      await page.getByRole('button', { name: 'Create User' }).click();
    } else {
      await expect(row).toContainText('Operations');
      if (action === 'update') {
        await row.getByRole('button', { name: 'Edit' }).click();
        await page.getByRole('checkbox', { name: 'Operations' }).uncheck();
        await page.getByRole('button', { name: 'Save', exact: true }).click();
      } else {
        await row.getByRole('button', { name: 'Delete' }).click();
        await page.getByRole('dialog').getByRole('button', { name: 'Delete' }).click();
      }
    }
    await expect(page.getByText(`User ${action}d`, { exact: true })).toBeVisible();
    await page.getByRole('link', { name: 'Groups', exact: true }).click();
    const members = page.getByRole('row').filter({ hasText: 'Operations' }).getByRole('cell').nth(3);
    await expect(members).toHaveText(action === 'create' ? '1' : '0', { timeout: 3000 });
  });
}
