import type { Locator, Page } from '@playwright/test';
import { test, expect } from './_test';
import { loginAsAdmin } from './_helpers';

// Create VM offers paths and names read from the selected host's own
// filesystem, so none of them may survive a change of host (issue #80).
// Host info is synthetic and every create request is intercepted.

const HOST_A = 'fixture-host-a';
const HOST_B = 'fixture-host-b';
const ISO_A = '/fixture/host-a/install.iso';

const infoA = {
  isos: [ISO_A, '/fixture/host-a/other.iso'],
  bridges: ['br-a'],
  pools: [{ name: 'pool-a', path: '/fixture/host-a/pool' }],
  os_variants: ['variant-a'],
};
const infoB = {
  isos: [] as string[],
  bridges: ['br-b'],
  pools: [{ name: 'pool-b', path: '/fixture/host-b/pool' }],
  os_variants: ['variant-b'],
};

interface CreateRequest { host: string | null; body: Record<string, unknown> }

async function openCreateVM(page: Page, hostB: typeof infoB = infoB, holdHostB?: Promise<void>) {
  const creates: CreateRequest[] = [];
  await page.route('**/api/hosts', async route => {
    const response = await route.fetch();
    const [base] = await response.json();
    await route.fulfill({ json: [
      { ...base, id: HOST_A, ip: '192.0.2.10', status: 'online' },
      { ...base, id: HOST_B, ip: '192.0.2.20', status: 'online' },
    ] });
  });
  await page.route(/\/api\/vm-create-info\?/, async route => {
    const host = new URL(route.request().url()).searchParams.get('host');
    if (host === HOST_B) await holdHostB;
    await route.fulfill({ json: host === HOST_B ? hostB : infoA });
  });
  await page.route(/\/api\/vm-create\?/, async route => {
    creates.push({
      host: new URL(route.request().url()).searchParams.get('host'),
      body: route.request().postDataJSON(),
    });
    await route.fulfill({ status: 409, json: { error: 'Synthetic request intercepted' } });
  });
  await loginAsAdmin(page);
  await page.goto('/vms');
  await page.getByRole('button', { name: '+ Create VM', exact: true }).click();
  const modal = page.getByRole('dialog');
  await modal.getByPlaceholder('e.g. ubuntu-web-01').fill('fixture-vm');
  await expect(field(modal, 'ISO image').locator('select')).toHaveValue(ISO_A);
  return { modal, creates };
}

/** The label of a field together with its control. */
function field(modal: Locator, label: string) {
  return modal.getByText(label, { exact: true }).locator('xpath=..');
}

async function pickHost(modal: Locator, id: string) {
  await modal.getByPlaceholder('e.g. ubuntu-web-01').focus(); // the list opens on focus
  const picker = field(modal, 'Host').first();
  await picker.locator('input').click();
  await picker.getByText(id, { exact: true }).click();
  await expect(picker.locator('input')).toHaveValue(new RegExp(`^${id} `));
  // The picker closes 120 ms after losing focus; let that timer finish so it
  // cannot close the list a following pick has just reopened.
  await modal.page().waitForTimeout(200);
}

const submit = (modal: Locator) => modal.getByRole('button', { name: 'Create VM', exact: true }).click();

test('changing to a host without ISOs clears the previous host ISO and blocks submission', async ({ page }) => {
  const { modal, creates } = await openCreateVM(page);
  await pickHost(modal, HOST_B);
  await expect(modal.getByText('0 found on host')).toBeVisible();
  await expect(field(modal, 'ISO image').locator('input')).toHaveValue('');
  await submit(modal);
  await expect(modal.getByText('Pick an ISO or switch install source.')).toBeVisible();
  expect(creates).toEqual([]);
});

test('no previous-host path is submitted while the new host info is still loading', async ({ page }) => {
  let release = () => {};
  const held = new Promise<void>(resolve => { release = resolve; });
  const { modal, creates } = await openCreateVM(page, { ...infoB, isos: ['/fixture/host-b/install.iso'] }, held);
  await pickHost(modal, HOST_B);
  await expect(modal.getByText('Loading options…')).toBeVisible();
  await submit(modal);
  await expect(modal.getByText('Pick an ISO or switch install source.')).toBeVisible();
  expect(creates).toEqual([]);

  release();
  await expect(field(modal, 'ISO image').locator('select')).toHaveValue('/fixture/host-b/install.iso');
  await submit(modal);
  await expect.poll(() => creates.length).toBe(1);
  expect(creates[0]).toMatchObject({
    host: HOST_B,
    body: { iso_path: '/fixture/host-b/install.iso', bridge: 'br-b', pool_path: '/fixture/host-b/pool' },
  });
});

test('returning to a host with cached info restores its defaults', async ({ page }) => {
  const { modal, creates } = await openCreateVM(page);
  await pickHost(modal, HOST_B);
  await expect(modal.getByText('0 found on host')).toBeVisible();
  await pickHost(modal, HOST_A);
  await expect(field(modal, 'ISO image').locator('select')).toHaveValue(ISO_A);
  // Picking the host that is already selected must not discard a choice.
  await field(modal, 'ISO image').locator('select').selectOption('/fixture/host-a/other.iso');
  await pickHost(modal, HOST_A);
  await submit(modal);
  await expect.poll(() => creates.length).toBe(1);
  expect(creates[0]).toMatchObject({
    host: HOST_A,
    body: { iso_path: '/fixture/host-a/other.iso', bridge: 'br-a', pool_path: '/fixture/host-a/pool' },
  });
});

test('import path, bridge, pool and OS variant do not carry over to the new host', async ({ page }) => {
  const { modal, creates } = await openCreateVM(page);
  await modal.getByText('Advanced', { exact: true }).click();
  await field(modal, 'OS variant').locator('select').selectOption('variant-a');
  await modal.getByRole('radio', { name: 'Import existing disk' }).click();
  await field(modal, 'Existing disk image path').locator('input').fill('/fixture/host-a/disk.qcow2');
  await pickHost(modal, HOST_B);
  await expect(modal.getByText('1 bridges on host')).toBeVisible();
  await submit(modal);
  await expect(modal.getByText('Provide the path to the existing disk image.')).toBeVisible();
  expect(creates).toEqual([]);

  await field(modal, 'Existing disk image path').locator('input').fill('/fixture/host-b/disk.qcow2');
  await submit(modal);
  await expect.poll(() => creates.length).toBe(1);
  expect(creates[0]).toMatchObject({
    host: HOST_B,
    body: { import_disk: '/fixture/host-b/disk.qcow2', bridge: 'br-b', pool_path: '/fixture/host-b/pool' },
  });
  expect(creates[0].body).not.toHaveProperty('os_variant');
  // Settings that do not depend on the host are kept.
  expect(creates[0].body).toMatchObject({ name: 'fixture-vm' });
});

test('ISO shown after changing host under another install source is the one submitted', async ({ page }) => {
  const { modal, creates } = await openCreateVM(page, { ...infoB, isos: ['/fixture/host-b/install.iso'] });
  await modal.getByRole('radio', { name: 'Import existing disk' }).click();
  await pickHost(modal, HOST_B);
  await expect(modal.getByText('1 bridges on host')).toBeVisible();
  await modal.getByRole('radio', { name: 'From ISO' }).click();
  await expect(field(modal, 'ISO image').locator('select')).toHaveValue('/fixture/host-b/install.iso');
  await submit(modal);
  await expect.poll(() => creates.length).toBe(1);
  expect(creates[0]).toMatchObject({ host: HOST_B, body: { iso_path: '/fixture/host-b/install.iso' } });
});

test('every OS variant of the host can be chosen', async ({ page }) => {
  // virt-install knows more than a thousand, and Ubuntu and Windows come last.
  const variants = [...Array.from({ length: 1000 }, (_, i) => `variant-${i}`), 'win11'];
  const { modal, creates } = await openCreateVM(page, { ...infoB, isos: ['/fixture/host-b/install.iso'], os_variants: variants });
  await pickHost(modal, HOST_B);
  await modal.getByText('Advanced', { exact: true }).click();
  await field(modal, 'OS variant').locator('select').selectOption('win11');
  await submit(modal);
  await expect.poll(() => creates.length).toBe(1);
  expect(creates[0]).toMatchObject({ host: HOST_B, body: { os_variant: 'win11' } });
});

for (const [answer, reply] of [
  ['success', { json: { success: true } }],
  ['failure', { status: 409, json: { error: 'Synthetic failure' } }],
] as const) {
  test(`the ${answer} of a VM whose dialog was closed leaves the next one alone`, async ({ page }) => {
    const { modal } = await openCreateVM(page);
    let release = () => {};
    const held = new Promise<void>(resolve => { release = resolve; });
    await page.route(/\/api\/vm-create\?/, async route => {
      await held;
      await route.fulfill(reply);
    });
    await submit(modal);
    await expect(modal.getByRole('button', { name: 'Creating VM…' })).toBeVisible();
    await page.keyboard.press('Escape');
    await expect(modal).toBeHidden();

    await page.getByRole('button', { name: '+ Create VM', exact: true }).click();
    await modal.getByPlaceholder('e.g. ubuntu-web-01').fill('second-vm');
    release();
    await expect(page.getByText(answer === 'success' ? 'VM "fixture-vm" created' : 'Create failed: Synthetic failure')).toBeVisible();
    await expect(modal.getByRole('button', { name: 'Create VM', exact: true })).toBeEnabled();
    await expect(modal.getByPlaceholder('e.g. ubuntu-web-01')).toHaveValue('second-vm');
    await expect(modal.getByText('Synthetic failure')).toHaveCount(0);
  });
}
