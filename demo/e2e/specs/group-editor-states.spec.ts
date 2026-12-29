import { test, expect, type Page } from '@playwright/test';
import { loginAsAdmin } from './_helpers';
import { mockGet, refreshQueries } from './_queries';

// The group and user editors must not present a failed list of choices as an
// empty one, nor lose what the admin entered (issue #143). Saves are intercepted.

const role = { id: 'r1', name: 'Fixture role', permissions: [], built_in: false };
const group = { id: 'g1', name: 'Fixture group', role_ids: ['r1'], member_count: 1 };
const user = (id: string, groups: string[]) => ({ id, username: id, enabled: true, role_ids: ['r1'], group_ids: groups });
const users = [user('alice', ['g1']), user('bob', [])];

async function setup(page: Page) {
  await page.clock.install();
  await loginAsAdmin(page);
  const saved: Record<string, unknown> = {};
  await page.route(/\/api\/(groups|users)\/.+/, async route => {
    const r = route.request();
    if (r.method() === 'GET') return route.fallback();
    saved[new URL(r.url()).pathname] = r.postDataJSON();
    await route.fulfill({ json: { ok: true } });
  });
  return {
    saved,
    groups: await mockGet(page, '**/api/groups', [group]),
    roles: await mockGet(page, '**/api/roles', { roles: [role], permissions: [] }),
    users: await mockGet(page, '**/api/users', users),
  };
}

const failed = (what: string) => new RegExp(`^The list of ${what} failed to load`);

test('failed users: reported, draft kept, members left alone on save', async ({ page }) => {
  const api = await setup(page);
  api.users.status = 503;
  await page.goto('/settings/groups');
  await page.getByRole('button', { name: 'Edit' }).click();
  const dialog = page.getByRole('dialog');
  await expect(dialog.getByText(failed('users'))).toBeVisible();
  await expect(dialog.getByText('No users yet.')).toHaveCount(0);
  await expect(dialog.getByText('Members (0)')).toHaveCount(0);
  await expect(dialog.getByRole('checkbox', { name: 'Fixture role' })).toBeChecked();
  await dialog.locator('textarea').fill('draft');
  await dialog.getByRole('button', { name: 'Save' }).click();
  await expect(dialog).toHaveCount(0);
  expect(Object.keys(api.saved)).toEqual(['/api/groups/g1']);
  expect(api.saved['/api/groups/g1']).toMatchObject({ description: 'draft', role_ids: ['r1'] });
});

test('failed roles: reported, and kept on save', async ({ page }) => {
  const api = await setup(page);
  api.roles.status = 503;
  await page.goto('/settings/groups');
  await page.getByRole('button', { name: 'Edit' }).click();
  const dialog = page.getByRole('dialog');
  await expect(dialog.getByText(failed('roles'))).toBeVisible();
  await expect(dialog.getByText('No roles defined yet.')).toHaveCount(0);
  await expect(dialog.getByText('Members (1)')).toBeVisible();
  await dialog.getByRole('button', { name: 'Save' }).click();
  await expect(dialog).toHaveCount(0);
  expect(api.saved['/api/groups/g1']).toMatchObject({ role_ids: ['r1'] });
});

test('a list that recovers or changes keeps the edits made so far', async ({ page }) => {
  const api = await setup(page);
  api.users.status = 503;
  await page.goto('/settings/groups');
  await page.getByRole('button', { name: 'Edit' }).click();
  const dialog = page.getByRole('dialog');
  await expect(dialog.getByText(failed('users'))).toBeVisible();
  await dialog.locator('textarea').fill('draft');
  api.users.status = 200;
  await refreshQueries(page);
  await expect(dialog.getByRole('checkbox', { name: 'alice' })).toBeChecked();
  await dialog.getByRole('checkbox', { name: 'bob' }).check();
  // Someone else adds carol meanwhile.
  api.users.json = [...users, user('carol', ['g1'])];
  await refreshQueries(page);
  await expect(dialog.getByText('Members (3)')).toBeVisible();
  await expect(dialog.locator('textarea')).toHaveValue('draft');
  await dialog.getByRole('button', { name: 'Save' }).click();
  await expect(dialog).toHaveCount(0);
  expect(JSON.stringify(api.saved['/api/groups/g1/members'])).toContain('["alice","bob","carol"]');
});

test('the user editor reports failed roles and groups', async ({ page }) => {
  const api = await setup(page);
  api.roles.status = 503;
  api.groups.status = 503;
  await page.goto('/settings/users');
  await page.getByRole('row', { name: /alice/ }).getByRole('button', { name: 'Edit' }).click();
  const dialog = page.getByRole('dialog');
  await expect(dialog.getByText(failed('roles'))).toBeVisible();
  await expect(dialog.getByText(failed('groups'))).toBeVisible();
  await expect(dialog.getByText(/defined yet/)).toHaveCount(0);
  await dialog.getByRole('button', { name: 'Save' }).click();
  await expect(dialog).toHaveCount(0);
  expect(api.saved['/api/users/alice']).toMatchObject({ role_ids: ['r1'], group_ids: ['g1'] });
});

test('an administrator can turn off two-factor authentication for a user', async ({ page }) => {
  const api = await setup(page);
  api.users.json = users.map(u => ({ ...u, totp_enabled: u.id === 'alice' }));
  await page.goto('/settings/users');
  const edit = (name: RegExp) => page.getByRole('row', { name }).getByRole('button', { name: 'Edit' }).click();
  const dialog = page.getByRole('dialog');
  const off = dialog.getByRole('checkbox', { name: /Turn off two-factor/ });
  await edit(/bob/);
  await expect(dialog).toBeVisible();
  await expect(off).toHaveCount(0);
  await dialog.getByRole('button', { name: 'Cancel' }).click();
  await edit(/alice/);
  await dialog.getByRole('button', { name: 'Save' }).click();
  await expect(dialog).toHaveCount(0);
  expect(api.saved['/api/users/alice']).not.toHaveProperty('totp_enabled');
  await edit(/alice/);
  await off.check();
  await dialog.getByRole('button', { name: 'Save' }).click();
  await expect(dialog).toHaveCount(0);
  expect(api.saved['/api/users/alice']).toMatchObject({ totp_enabled: false });
});

test('a new group whose members failed to save is not created twice', async ({ page }) => {
  const api = await setup(page);
  const calls: string[] = [];
  let membersStatus = 500;
  await page.route('**/api/groups/new', async route => {
    calls.push('create');
    await route.fulfill({ json: { id: 'g2', ...route.request().postDataJSON() } });
  });
  await page.route('**/api/groups/g2/members', async route => {
    calls.push('members');
    await route.fulfill({ status: membersStatus, json: membersStatus === 200 ? { ok: true } : { error: 'fixture failure' } });
  });
  await page.goto('/settings/groups');
  await page.getByRole('button', { name: '+ Add Group' }).click();
  const dialog = page.getByRole('dialog');
  await dialog.getByRole('textbox').first().fill('new group');
  await dialog.getByRole('checkbox', { name: 'bob' }).check();
  const save = dialog.getByRole('button', { name: 'Create Group' });
  await save.click();
  await expect.poll(() => calls).toEqual(['create', 'members']);
  membersStatus = 200;
  await save.click();
  await expect(dialog).toHaveCount(0);
  expect(calls).toEqual(['create', 'members', 'members']);
  expect(api.saved['/api/groups/g2']).toMatchObject({ name: 'new group' });
});
