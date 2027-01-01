import { test, expect } from '@playwright/test';
import { loginAsAdmin } from './_helpers';
import { mockGet } from './_queries';

test('federated users keep their identity when an administrator edits local groups', async ({ page }) => {
  await loginAsAdmin(page);
  const user = {
    id: 'linked', username: 'sam', enabled: true, role_ids: [], group_ids: ['ops'],
    external_ids: [{ provider_id: 'directory', subject: 'external-sam' }],
  };
  const users = await mockGet(page, '**/api/users', [user]);
  await mockGet(page, '**/api/groups', [{ id: 'ops', name: 'Operations' }, { id: 'qa', name: 'Testing' }]);
  await page.route('**/api/users/linked', async route => {
    const edited = { ...user, ...route.request().postDataJSON() };
    users.json = [edited];
    await route.fulfill({ json: edited });
  });
  await page.goto('/settings/users');
  await expect(page.getByRole('columnheader', { name: 'Local groups' })).toBeVisible();
  const row = page.getByRole('row').filter({ hasText: 'sam' });
  await row.getByRole('button', { name: 'Edit' }).click();
  await expect(page.getByRole('group', { name: 'Local groups' })).toHaveAccessibleDescription(/Directory groups are not synced/);
  await page.getByRole('checkbox', { name: 'Operations' }).uncheck();
  await page.getByRole('checkbox', { name: 'Testing' }).check();
  const saving = page.waitForRequest(req => req.method() === 'PUT' && req.url().endsWith('/api/users/linked'));
  await page.getByRole('button', { name: 'Save', exact: true }).click();
  const payload = (await saving).postDataJSON();
  expect(payload.group_ids).toEqual(['qa']);
  expect(payload).not.toHaveProperty('external_ids');
  await expect(row).toContainText('Testing');
  await expect(row).not.toContainText('Operations');
  await expect(row.getByTitle('Federated identity')).toBeVisible();
});
