import { test, expect } from '@playwright/test';
import { loginAsAdmin } from './_helpers';
import { mockGet } from './_queries';

// The newest snapshot is the one that libvirt calls current, and the one that
// is most often reverted to (issue #264).

const UUID = '11111111-1111-4111-8111-111111111111';
const vm = { uuid: UUID, name: 'fixture-vm', host_id: 'fixture-a', state: 'running', cpu_count: 1, cpu_usage: 0,
  mem_total_mb: 1024, mem_usage_mb: 0, snapshot_count: 1, disks: [], networks: [], tags: [] };

for (const path of [`/snapshots/vm/${UUID}`, `/vms/${UUID}/snapshots`]) {
  test(`${path}: revert and delete the current snapshot after a question`, async ({ page }) => {
    await loginAsAdmin(page);
    await mockGet(page, '**/api/vms', [vm]);
    await mockGet(page, `**/api/vms/${UUID}`, vm);
    await mockGet(page, '**/api/vms/snapshots?*', { snapshots: [{ name: 'before-upgrade', state: 'shutoff', creation_time: '2026-01-01', is_current: true }] });
    const sent: { action: string; params: unknown }[] = [];
    await page.route('**/api/command', (route) => {
      const { action, params } = route.request().postDataJSON();
      sent.push({ action, params });
      return route.fulfill({ json: { success: true } });
    });
    await page.goto(path);
    const row = page.getByRole('row', { name: /before-upgrade/ });
    const dialog = page.getByRole('dialog');

    await row.getByRole('button', { name: 'Revert' }).click();
    await expect(dialog).toContainText('Everything the VM has written since then is permanently lost. The VM was not running then, so it will be off afterwards.');
    await dialog.getByRole('button', { name: 'Cancel' }).click();
    await row.getByRole('button', { name: 'Delete' }).click();
    await dialog.getByRole('button', { name: 'Cancel' }).click();
    await expect(dialog).toHaveCount(0);
    expect(sent).toEqual([]);

    await row.getByRole('button', { name: 'Revert' }).click();
    await dialog.getByRole('button', { name: 'Revert' }).click();
    await expect.poll(() => sent).toEqual([{ action: 'REVERT_SNAPSHOT', params: { name: 'before-upgrade' } }]);
    await row.getByRole('button', { name: 'Delete' }).click();
    await dialog.getByRole('button', { name: 'Delete' }).click();
    await expect.poll(() => sent.map((c) => c.action)).toEqual(['REVERT_SNAPSHOT', 'DELETE_SNAPSHOT']);
  });
}

test('a snapshot whose dialog was closed leaves the next dialog open', async ({ page }) => {
  await loginAsAdmin(page);
  await mockGet(page, '**/api/vms', [vm]);
  await mockGet(page, '**/api/vms/snapshots?*', { snapshots: [] });
  let release = () => {};
  const held = new Promise<void>((resolve) => { release = resolve; });
  await page.route('**/api/command', async (route) => {
    await held;
    await route.fulfill({ json: { success: true } });
  });
  await page.goto(`/vms/${UUID}`);
  const open = async () => {
    await page.getByRole('button', { name: /Actions/ }).click();
    await page.getByRole('menuitem', { name: /Snapshot/ }).click();
  };
  const dialog = page.getByRole('dialog');
  await open();
  await dialog.getByLabel('Name').fill('first');
  await dialog.getByRole('button', { name: 'Create Snapshot' }).click();
  await dialog.getByRole('button', { name: 'Cancel' }).click();
  await expect(dialog).toHaveCount(0);

  await open();
  await dialog.getByLabel('Name').fill('second');
  release();
  await expect(page.getByText('Snapshot "first" created')).toBeVisible();
  await expect(dialog.getByRole('button', { name: 'Create Snapshot' })).toBeEnabled();
  await expect(dialog.getByLabel('Name')).toHaveValue('second');
});

test('a snapshot gets the entered name, however fast it was entered', async ({ page }) => {
  await loginAsAdmin(page);
  await mockGet(page, '**/api/vms', [vm]);
  await mockGet(page, '**/api/vms/snapshots?*', { snapshots: [] });
  const names: string[] = [];
  await page.route('**/api/command', (route) => {
    names.push(route.request().postDataJSON().params.name);
    return route.fulfill({ json: { success: true } });
  });
  await page.goto(`/vms/${UUID}`);
  for (const name of ['first', 'second']) {
    await page.getByRole('button', { name: /Actions/ }).click();
    // Opens the dialog and enters the name before the page is drawn again.
    await page.getByRole('menuitem', { name: /Snapshot/ }).evaluate(async (item: HTMLElement, value) => {
      item.click();
      let input: HTMLInputElement | null = null;
      for (let i = 0; i < 100 && !(input = document.querySelector('#snapshot-name')); i++) await Promise.resolve();
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')!.set!.call(input, value);
      input!.dispatchEvent(new Event('input', { bubbles: true }));
    }, name);
    await page.getByRole('dialog').getByRole('button', { name: 'Create Snapshot' }).click();
    await expect(page.getByText(`Snapshot "${name}" created`)).toBeVisible();
  }
  expect(names).toEqual(['first', 'second']);
});
