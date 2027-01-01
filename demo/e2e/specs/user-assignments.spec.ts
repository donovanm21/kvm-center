import { test, expect } from '@playwright/test';
import { loginAsAdmin } from './_helpers';
import { mockGet } from './_queries';

test('Users shows each role and local group ID once in first-seen order', async ({ page }) => {
  await loginAsAdmin(page);
  await mockGet(page, '**/api/users', [{
    id: 'sam', username: 'sam', enabled: true,
    role_ids: ['viewer', 'unknown', 'viewer'],
    group_ids: ['ops', 'dev', 'ops', 'ops2'],
  }]);
  await mockGet(page, '**/api/roles', { roles: [{ id: 'viewer', name: 'Viewer' }] });
  await mockGet(page, '**/api/groups', [
    { id: 'dev', name: 'Development' },
    { id: 'ops', name: 'Operations' },
    { id: 'ops2', name: 'Operations' },
  ]);

  await page.goto('/settings/users');
  const cells = page.getByRole('row').filter({ hasText: 'sam' }).getByRole('cell');
  await expect.soft(cells.nth(2).locator('span')).toHaveText(['Viewer', 'unknown']);
  await expect(cells.nth(3).locator('span')).toHaveText(['Operations', 'Development', 'Operations']);
});
