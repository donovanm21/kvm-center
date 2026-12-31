import { test, expect } from '@playwright/test';
import { loginAsAdmin } from './_helpers';
import { mockGet } from './_queries';

// The user menu, the Recent Tasks pane and the table headers work without a
// mouse.

test('the user menu works with the keyboard', async ({ page }) => {
  await loginAsAdmin(page);
  const avatar = page.getByRole('button', { name: 'User menu' });
  await avatar.press('Enter');
  await expect(page.getByRole('menuitem', { name: /Security/ })).toBeFocused();
  await page.keyboard.press('Escape');
  await expect(page.getByRole('menu')).toHaveCount(0);
  await expect(avatar).toBeFocused();

  await page.keyboard.press('Enter');
  await page.keyboard.press('ArrowUp');
  await expect(page.getByRole('menuitem', { name: 'Sign out' })).toBeFocused();
  await page.keyboard.press('Enter');
  await expect(page.locator('#login-username')).toBeVisible();
});

test('Recent Tasks works with the keyboard, and stays open behind the details', async ({ page }) => {
  await page.clock.install();
  await loginAsAdmin(page);
  const task = { request_id: 'r1', action: 'MIGRATE', host_id: 'host.fixture', submitted_at: '2026-01-02T03:04:05Z', outcome: 'pending' };
  const tasks = await mockGet(page, '**/api/tasks/recent?*', { entries: [task], count: 1 });
  await page.goto('/');
  const header = page.getByRole('button', { name: /^Recent Tasks/ });
  await header.press('Enter');
  const row = page.getByRole('button', { name: 'MIGRATE', exact: true });
  await row.press('Enter');
  const details = page.getByRole('dialog', { name: 'Task r1', exact: true });
  await expect(details.locator(':focus')).toHaveCount(1);
  const close = details.getByRole('button', { name: 'Close', exact: true });
  await close.focus();
  await page.keyboard.press('Tab');
  await expect(details.locator(':focus')).toHaveCount(1);
  await page.keyboard.press('Shift+Tab');
  await expect(close).toBeFocused();
  await expect(details.locator('dd').nth(2)).toHaveText('pending');

  await details.getByText('Submitted').click();
  await expect(row).toBeVisible();
  // The details follow the task.
  tasks.json = { entries: [{ ...task, outcome: 'success' }], count: 1 };
  await page.clock.fastForward(6000);
  await expect(details.locator('dd').nth(2)).toHaveText('success');

  await page.keyboard.press('Escape');
  await expect(details).toHaveCount(0);
  await expect(row).toBeFocused();
  await header.press('Space');
  await expect(row).toHaveCount(0);
});

test('a table can be sorted with the keyboard', async ({ page }) => {
  await loginAsAdmin(page);
  await mockGet(page, '**/api/vms', [{
    uuid: 'u1', name: 'vm.fixture', host_id: 'host.fixture', state: 'running', cpu_count: 1,
    mem_total_mb: 1024, mem_usage_mb: 0, disk_total_gb: 0, disk_usage_gb: 0, disks: [], networks: [],
  }]);
  await page.goto('/vms');
  const name = page.getByRole('columnheader', { name: 'Name', exact: true });
  await expect(name).toHaveAttribute('aria-sort', 'ascending');
  await name.getByRole('button').press('Enter');
  await expect(name).toHaveAttribute('aria-sort', 'descending');
  await page.keyboard.press('Enter');
  await expect(name).toHaveAttribute('aria-sort', 'ascending');
});

test('Recent Tasks restores focus to its header when the opening task rolls off the list', async ({ page }) => {
  await page.clock.install();
  await loginAsAdmin(page);
  const task = { request_id: 'first', action: 'START', host_id: 'host.fixture', submitted_at: '2026-01-02T03:04:05Z', outcome: 'success' };
  const tasks = await mockGet(page, '**/api/tasks/recent?*', { entries: [task], count: 1 });
  await page.goto('/');
  const header = page.getByRole('button', { name: /^Recent Tasks/ });
  await header.press('Enter');
  const row = page.locator('.task-action').filter({ hasText: 'START' });
  await row.press('Enter');
  const details = page.getByRole('dialog', { name: 'Task first', exact: true });
  await expect(details).toBeVisible();
  const newer = Array.from({ length: 8 }, (_, i) => ({ ...task, request_id: 'next-' + i, action: 'STOP' }));
  tasks.json = { entries: [...newer, task], count: 9 };
  await page.clock.fastForward(6000);
  await expect(row).toHaveCount(0);
  await expect(page.locator('.task-action')).toHaveCount(8);
  await details.getByRole('button', { name: 'Close', exact: true }).press('Escape');
  await expect(details).toHaveCount(0);
  await expect(header).toBeFocused();
  await page.keyboard.press('Tab');
  await expect(page.locator('.task-action').first()).toBeFocused();
});
