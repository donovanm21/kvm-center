import { test, expect } from '@playwright/test';
import { loginAsAdminMobile } from './_helpers';
import { holdAnswers, mockGet } from './_queries';

test('mobile VMs retains both filters and keyboard focus through refresh failure and retry', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await loginAsAdminMobile(page);
  const inventory = (name: string) => [name, 'west-off', 'east'].map((label, index) => ({
    name: label, uuid: String(index), host_id: 'node', state: index === 1 ? 'stopped' : 'running',
    cpu_count: 2, mem_total_mb: 1024, tags: [],
  }));
  const api = await mockGet(page, '**/api/vms', inventory('west-1'));
  await page.goto('/m/vms');
  const screen = page.getByTestId('mobile-vms');
  const filter = screen.getByRole('textbox', { name: /Filter VMs/ });
  await filter.fill('west');
  const running = screen.getByRole('button', { name: 'running' });
  await running.click();
  const cards = screen.locator('.m-card-title');
  await expect(cards).toHaveText(['west-1']);

  api.status = 503;
  const refresh = screen.getByRole('button', { name: 'Refresh' });
  await refresh.focus();
  await page.keyboard.press('Enter');
  await expect(screen.getByRole('alert')).toContainText('Showing the last known list');
  await expect(cards).toHaveText(['west-1']);
  const retry = screen.getByRole('button', { name: 'Retry' });
  await expect(retry).toBeFocused();

  api.status = 200;
  api.json = inventory('west-2');
  const release = holdAnswers(api);
  try {
    await page.keyboard.press('Enter');
    await expect(screen.getByRole('status')).toContainText('Refreshing');
    await expect(screen.getByRole('button', { name: /Retry|Refresh/ })).toBeDisabled();
    await expect(cards).toHaveText(['west-1']);
  } finally {
    release();
  }
  await expect(cards).toHaveText(['west-2']);
  await expect(screen.getByRole('alert')).toHaveCount(0);
  await expect(refresh).toBeFocused();
  await expect(filter).toHaveValue('west');
  await expect(running).toHaveAttribute('aria-pressed', 'true');
});
