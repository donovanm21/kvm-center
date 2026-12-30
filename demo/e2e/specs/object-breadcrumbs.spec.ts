import { expect, test } from './_test';
import { loginAsAdmin } from './_helpers';

test('VM navigation connects the current tab, VM summary, siblings and host', async ({ page }) => {
  await loginAsAdmin(page);
  const [vm] = await (await page.request.get('/api/vms')).json();
  const vmPath = '/vms/' + encodeURIComponent(vm.uuid);
  const hostPath = '/hosts/' + encodeURIComponent(vm.host_id);
  await page.goto(vmPath + '/monitor');
  const nav = page.getByRole('navigation', { name: 'breadcrumb' });
  const current = nav.locator('[aria-current="page"]');
  await expect(current).toHaveText('Monitor');
  await expect(nav).not.toContainText(vm.uuid);
  const summary = nav.getByRole('link', { name: vm.name, exact: true });
  await expect(summary).toHaveAttribute('href', vmPath);
  await summary.focus();
  await page.keyboard.press('Enter');
  await expect(current).toHaveText(vm.name);
  await page.getByRole('link', { name: 'Tasks', exact: true }).click();
  await expect(current).toHaveText('Tasks');
  await expect(page.getByRole('region', { name: 'Task history' })).toBeVisible();
  await nav.locator('a[href$="/vms"]').click();
  await expect(page).toHaveURL(url => url.pathname === hostPath + '/vms');
  await expect(current).toHaveText('VMs');
  await page.reload();
  await nav.getByRole('link', { name: vm.host_id, exact: true }).click();
  await expect(current).toHaveText(vm.host_id);
  await nav.getByRole('link', { name: 'Hosts', exact: true }).click();
  await expect(page).toHaveURL(/\/hosts$/);
  await page.goBack();
  await expect(current).toHaveText(vm.host_id);
});

test('VM-only users can return to the permitted list without links into host detail', async ({ page }) => {
  await page.route('**/api/auth/me', async route => {
    const response = await route.fetch();
    await route.fulfill({ response, json: { ...await response.json(), permissions: ['vm.view'] } });
  });
  await loginAsAdmin(page);
  const [vm] = await (await page.request.get('/api/vms')).json();
  await page.goto('/vms/' + encodeURIComponent(vm.uuid));
  const nav = page.getByRole('navigation', { name: 'breadcrumb' });
  await expect(nav.locator('[aria-current="page"]')).toHaveText(vm.name);
  await expect(nav).not.toContainText(vm.host_id);
  await expect(page.locator('main a[href^="/hosts/"]')).toHaveCount(0);
  await nav.getByRole('link', { name: 'Virtual Machines' }).click();
  await expect(page).toHaveURL(/\/vms$/);
});

test('a missing VM offers a list link without presenting a route ID as its name', async ({ page }) => {
  await loginAsAdmin(page);
  await page.goto('/vms/unknown-fixture-id/hardware');
  await expect(page.getByRole('heading', { name: 'VM not found' })).toBeVisible();
  const nav = page.getByRole('navigation', { name: 'breadcrumb' });
  await expect(nav).not.toContainText('unknown-fixture-id');
  await expect(nav.getByRole('link', { name: 'Virtual Machines' })).toHaveAttribute('href', '/vms');
});

test('duplicate VM reports use the same host as detail and keep special characters in one URL segment', async ({ page }) => {
  await loginAsAdmin(page);
  const [vm] = await (await page.request.get('/api/vms')).json();
  const [host] = await (await page.request.get('/api/hosts')).json();
  const id = 'Rack B #2';
  await page.route('**/api/hosts', route => route.fulfill({ json: [{ ...host, id }, host] }));
  await page.route('**/api/vms', route => route.fulfill({ json: [
    { ...vm, host_id: id, name: 'current' }, { ...vm, host_id: host.id, name: 'previous' },
  ] }));
  await page.goto('/vms/' + encodeURIComponent(vm.uuid));
  const nav = page.getByRole('navigation', { name: 'breadcrumb' });
  await expect(nav.locator('[aria-current="page"]')).toHaveText('current');
  await nav.getByRole('link', { name: id, exact: true }).click();
  await expect(nav.locator('[aria-current="page"]')).toHaveText(id);
  await page.getByRole('link', { name: 'VMs', exact: true }).click();
  await expect(page).toHaveURL(/\/hosts\/Rack%20B%20%232\/vms$/);
  await expect(nav.locator('[aria-current="page"]')).toHaveText('VMs');
});
