import type { Page } from '@playwright/test';
import { test, expect } from './_test';
import { loginAsAdmin } from './_helpers';

// Hosts and VMs are synthetic; nothing is sent to an agent.
const uuid = '11111111-1111-4111-8111-111111111111';
async function fixture(page: Page) {
  await page.route('**/api/hosts', async route => {
    const [base] = await (await route.fetch()).json();
    await route.fulfill({ json: ['fixture-a', 'fixture-b', 'other-c'].map((id, i) => (
      { ...base, id, ip: `192.0.2.${10 + i}`, status: 'online', last_seen: new Date().toISOString(), maintenance_mode: false, mem_free_mb: 8192 })) });
  });
  await page.route('**/api/vms', async route => {
    const [base] = await (await route.fetch()).json();
    await route.fulfill({ json: [{ ...base, uuid, name: 'fixture-vm', host_id: 'fixture-a', state: 'running', mem_total_mb: 256, snapshot_count: 0, pci_devices: [] }] });
  });
  await page.route('**/api/migrations', route => route.fulfill({ json: [] }));
  await page.route(/\/api\/vm-create-info\?/, route => route.fulfill({ json: { isos: [], bridges: ['br0'], pools: [], os_variants: [] } }));
  await loginAsAdmin(page);
}

test('Create VM: host and install source can be chosen with the keyboard', async ({ page }) => {
  await page.clock.install();
  await fixture(page);
  await page.goto('/vms');
  await page.getByRole('button', { name: '+ Create VM', exact: true }).click();
  const modal = page.getByRole('dialog');
  const host = modal.getByRole('combobox', { name: 'Host', exact: true });
  const hosts = modal.getByRole('listbox', { name: 'Hosts' });
  await expect(host).toBeVisible();
  await host.focus();
  await host.blur(); await host.focus();
  // Let any stale blur timeout run before using the reopened list.
  await page.clock.fastForward(250);
  await expect(hosts.getByRole('option')).toHaveCount(3);
  await page.keyboard.press('ArrowDown');
  await page.keyboard.press('Enter');
  await expect(host).toHaveValue(/^fixture-b /);
  await expect(hosts).toHaveCount(0);

  // Typing right after a choice starts a new search.
  await page.keyboard.type('oth');
  await expect(hosts.getByRole('option')).toHaveCount(1);
  await page.keyboard.press('Enter');
  await expect(host).toHaveValue(/^other-c /);

  await modal.getByLabel('Memory (MB)').focus();
  await page.keyboard.press('Tab'); await page.keyboard.press('Tab');
  await expect(modal.getByRole('radio', { name: 'Import existing disk' })).toBeFocused();
  await page.keyboard.press('Space');
  await expect(modal.getByRole('radio', { name: 'Import existing disk' })).toBeChecked();
  await expect(modal.getByText('Existing disk image path')).toBeVisible();
});

test('Migrate: live can be chosen with the keyboard', async ({ page }) => {
  await fixture(page);
  await page.goto(`/vms/${uuid}`);
  await page.getByRole('button', { name: /^Actions/i }).click();
  await page.getByRole('menuitem', { name: /Migrate/ }).click();
  const modal = page.getByRole('dialog');
  await modal.getByRole('tab', { name: 'Offline (Recommended)' }).focus();
  await page.keyboard.press('Tab');
  await expect(modal.getByRole('tab', { name: 'Live', exact: true })).toBeFocused();
  await page.keyboard.press('Enter');
  await expect(modal.getByRole('tab', { name: 'Live', exact: true })).toHaveAttribute('aria-selected', 'true');
  await expect(modal.getByRole('button', { name: 'Live Migrate', exact: true })).toBeVisible();
});
