import { test, expect } from '@playwright/test';
import { loginAsAdmin } from './_helpers';

// Presentation regression only: inventory responses are mocked with synthetic
// memory values. This does not establish telemetry/backend accuracy.
for (const fixture of [
  { total: 256, used: 256, label: '256 / 256 MiB' },
  { total: 1536, used: 1024, label: '1.0 / 1.5 GiB' },
]) {
  test(`memory presentation: ${fixture.total} MiB in list and Monitor`, async ({ page }) => {
    let uuid = '';
    await page.route('**/api/vms', async route => {
      const response = await route.fetch();
      const [vm] = await response.json();
      uuid = vm.uuid;
      await route.fulfill({ response, json: [{ ...vm, name: 'synthetic-memory-fixture', mem_total_mb: fixture.total, mem_usage_mb: fixture.used }] });
    });
    await loginAsAdmin(page);
    await page.goto('/vms');
    const row = page.getByRole('row').filter({ hasText: 'synthetic-memory-fixture' });
    await expect(row).toContainText(fixture.label);
    await row.getByRole('link', { name: 'synthetic-memory-fixture', exact: true }).click();
    await expect(page).toHaveURL(new RegExp(`/vms/${encodeURIComponent(uuid)}`));
    await page.getByRole('link', { name: 'Monitor', exact: true }).click();
    await expect(page.getByText(fixture.label, { exact: true })).toBeVisible();
  });
}

test('a VM with less than a gibibyte never shows 0.0 GiB', async ({ page }) => {
  let vm: any;
  await page.route('**/api/vms*', async route => {
    vm ??= (await (await route.fetch()).json())[0];
    await route.fulfill({ json: [{ ...vm, name: 'synthetic-memory-fixture', mem_total_mb: 48, mem_usage_mb: 12, disk_total_gb: 20, disk_usage_gb: 5 }] });
  });
  await loginAsAdmin(page);
  const id = () => encodeURIComponent(vm.uuid), host = () => encodeURIComponent(vm.host_id);
  await page.goto('/vms');
  await expect(page.getByText('12 / 48 MiB')).toBeVisible();
  for (const path of [`/vms/${id()}`, `/hosts/${host()}/vms`, '/m/vms', `/m/vms/${id()}`, `/m/hosts/${host()}`]) {
    await page.goto(path);
    await expect(page.getByText(/48 MiB/).first(), path).toBeVisible();
    await expect(page.getByText(/(^|[^\d.])0\.0 Gi?B/), path).toHaveCount(0);
  }
});
