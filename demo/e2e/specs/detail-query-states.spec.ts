import { test, expect, type Page } from '@playwright/test';
import { loginAsAdmin } from './_helpers';

// A detail page may say that a VM or host is gone only after a successful
// answer without it (issue #132). All inventory here is synthetic and read-only.

const UUID = '11111111-1111-4111-8111-111111111111';
const host = { id: 'fixture-a', ip: '192.0.2.10', agent_port: 8081, cpu_usage: 10, cpu_count: 4, mem_usage: 25,
  mem_total_mb: 4096, mem_free_mb: 3072, vm_count: 1, status: 'online', last_seen: '2026-01-15T12:00:00Z' };
const vm = { uuid: UUID, name: 'fixture-vm', host_id: host.id, state: 'stopped', cpu_count: 1, cpu_usage: 0,
  mem_total_mb: 1024, mem_usage_mb: 0, disk_total_gb: 1, disk_usage_gb: 0, snapshot_count: 0, disks: [], networks: [], tags: [] };

type Answer = unknown[] | 503;

/** Serves one inventory endpoint from a value the test can change. */
async function serve(page: Page, endpoint: 'vms' | 'hosts', state: { answer: Answer; hold?: Promise<void> }) {
  await page.route(`**/api/${endpoint}`, async route => {
    await state.hold;
    if (state.answer === 503) await route.fulfill({ status: 503, json: { error: 'Synthetic unavailable' } });
    else await route.fulfill({ json: state.answer });
  });
}

function gate() {
  let release!: () => void;
  const promise = new Promise<void>(resolve => { release = resolve; });
  return { promise, release };
}

const unavailable = (label: string) => `${label} unavailable. Retry by refreshing the page.`;

for (const [name, vmPath, hostPath] of [
  ['desktop', `/vms/${UUID}`, null],
  ['mobile', `/m/vms/${UUID}`, `/m/hosts/${host.id}`],
] as const) {
  test(`${name}: a failed VM inventory is not a missing VM, and recovers`, async ({ page }) => {
    const vms: { answer: Answer } = { answer: 503 };
    await serve(page, 'hosts', { answer: [host] });
    await serve(page, 'vms', vms);
    await loginAsAdmin(page);
    await page.goto(vmPath);
    await expect(page.getByText(unavailable('VM inventory'), { exact: true })).toBeVisible();
    await expect(page.getByText(/VM not found|deleted or migrated/)).toHaveCount(0);
    vms.answer = [vm];
    await page.reload();
    await expect(page.getByText('fixture-vm', { exact: true }).first()).toBeVisible();
    await expect(page.getByText(unavailable('VM inventory'), { exact: true })).toHaveCount(0);
  });

  test(`${name}: only a loaded inventory without the VM reports it missing`, async ({ page }) => {
    await loginAsAdmin(page);
    const pending = gate();
    await serve(page, 'vms', { answer: [], hold: pending.promise });
    try {
      await page.goto(vmPath);
      await expect(page.getByText('Loading VM inventory…', { exact: true })).toBeVisible();
      await expect(page.getByText(/VM not found/)).toHaveCount(0);
      pending.release();
      await expect(page.getByText(/VM not found/)).toBeVisible();
    } finally { pending.release(); }
  });

  test(`${name}: details stay visible when a refresh fails`, async ({ page }) => {
    await page.clock.install();
    const vms: { answer: Answer } = { answer: [vm] };
    await serve(page, 'hosts', { answer: [host] });
    await serve(page, 'vms', vms);
    await loginAsAdmin(page);
    await page.goto(name === 'desktop' ? '/vms' : '/m/vms');
    await page.getByRole('link', { name: /fixture-vm/ }).first().click();
    await expect(page).toHaveURL(new RegExp(`${vmPath}$`));
    vms.answer = 503;
    // The desktop page polls; the phone page reloads stale data when opened.
    if (name === 'mobile') {
      await page.getByRole('button', { name: '← VMs' }).click();
      await page.clock.fastForward(11_000);
      await page.getByRole('link', { name: /fixture-vm/ }).first().click();
    } else await page.clock.fastForward(61_000);
    await page.clock.runFor(2000); // the query's single retry
    await expect(page.getByText('VM inventory: showing last known data; refresh failed.', { exact: true })).toBeVisible();
    await expect(page.getByText('fixture-vm', { exact: true }).first()).toBeVisible();
    await expect(page.getByText(/VM not found/)).toHaveCount(0);
  });

  if (hostPath) {
    test(`${name}: host page separates unavailable from missing and empty`, async ({ page }) => {
      const hosts: { answer: Answer } = { answer: 503 };
      const vms: { answer: Answer } = { answer: 503 };
      await serve(page, 'hosts', hosts);
      await serve(page, 'vms', vms);
      await loginAsAdmin(page);
      await page.goto(hostPath);
      await expect(page.getByText(unavailable('Hypervisors'), { exact: true })).toBeVisible();
      await expect(page.getByText(/not found/)).toHaveCount(0);

      hosts.answer = [host];
      await page.reload();
      await expect(page.getByText(unavailable('VM inventory'), { exact: true })).toBeVisible();
      await expect(page.getByText('No VMs.', { exact: true })).toHaveCount(0);

      vms.answer = [];
      await page.reload();
      await expect(page.getByText('No VMs.', { exact: true })).toBeVisible();

      hosts.answer = [];
      await page.reload();
      await expect(page.getByText(/not found/)).toBeVisible();
    });
  }
}
