import { expect, test } from './_test';
import { loginAsAdmin } from './_helpers';
import { holdAnswers, mockGet } from './_queries';

for (const type of ['hosts', 'vms']) {
  test(type + ' task filters and page belong to the history entry', async ({ page }) => {
    await loginAsAdmin(page);
    const [vm] = await (await page.request.get('/api/vms')).json();
    const isHost = type === 'hosts';
    const detail = isHost ? '/hosts/' + encodeURIComponent(vm.host_id) : '/vms/' + encodeURIComponent(vm.uuid);
    const destination = isHost ? '/vms/' + encodeURIComponent(vm.uuid) : '/hosts/' + encodeURIComponent(vm.host_id);
    const entries = Array.from({ length: 15 }, (_, i) => ({
      action: 'START', host_id: vm.host_id, vm_name: vm.name, vm_uuid: vm.uuid,
      request_id: 'job-' + i, submitted_at: '2026-01-02T03:04:05Z',
      outcome: i === 0 ? 'success' : 'failed', actor_id: 'operator-' + i,
      message: i === 1 ? 'unrelated error' : 'disk & network',
    }));
    const endpoint = await mockGet(page, '**/api/tasks/recent?' + (isHost ? 'host_id' : 'vm_uuid') + '=*', { entries });
    const url = detail + '/tasks?from=inventory#activity';
    await page.goto(url);
    const panel = page.getByRole('region', { name: 'Task history' });
    const search = panel.getByRole('searchbox');
    const outcome = panel.getByLabel('Task outcome');
    const size = panel.getByLabel('Rows');
    await expect(panel.locator('tbody tr')).toHaveCount(15);
    await search.pressSequentially('disk & network');
    await outcome.selectOption('failed');
    await size.selectOption('10');
    await panel.getByTitle('Next', { exact: true }).click();
    const verify = async () => {
      await expect(search).toHaveValue('disk & network');
      await expect(outcome).toHaveValue('failed');
      await expect(size).toHaveValue('10');
      await expect(panel).toContainText('11–13 of 13 tasks');
      await expect(panel.locator('tbody tr').first()).toContainText('operator-12');
      await expect(page).toHaveURL(url);
    };
    await verify();
    const target = isHost ? vm.name : vm.host_id;
    await panel.getByRole('link', { name: target, exact: true }).first().press('Enter');
    await expect(page).toHaveURL(destination);
    await page.goBack();
    await verify();
    await page.goForward();
    await expect(page).toHaveURL(destination);
    await page.goBack();
    const release = holdAnswers(endpoint);
    try {
      await page.reload({ waitUntil: 'domcontentloaded' });
      await expect(search).toHaveValue('disk & network');
    } finally { release(); }
    await verify();

    // A smaller response must clamp the page without losing the criteria.
    endpoint.json = { entries: entries.slice(0, 6) };
    await panel.getByRole('button', { name: 'Refresh' }).click();
    await expect(panel).toContainText('1–4 of 4 tasks');
    await expect(size).toHaveValue('10');
    await panel.getByRole('link', { name: target, exact: true }).first().click();
    await expect(page).toHaveURL(destination);
    // A fresh navigation to the very same object starts clean.
    await page.goto(url);
    await expect(search).toHaveValue('');
    await expect(outcome).toHaveValue('');
    await expect(size).toHaveValue('25');
    await expect(panel.locator('tbody tr')).toHaveCount(6);
  });
}

test('task searches do not carry over to a different account in the same tab', async ({ page }) => {
  await loginAsAdmin(page);
  const [host] = await (await page.request.get('/api/hosts')).json();
  await page.goto('/hosts/' + encodeURIComponent(host.id) + '/tasks');
  const panel = page.getByRole('region', { name: 'Task history' });
  await panel.getByRole('searchbox').fill('prior operator');
  await panel.getByLabel('Task outcome').selectOption('pending');
  await page.route('**/api/auth/me', async route => {
    const response = await route.fetch();
    const data = await response.json();
    await route.fulfill({ response, json: { ...data, user: { ...data.user, id: 'other-operator' } } });
  });
  await page.reload();
  await expect(panel.getByRole('searchbox')).toHaveValue('');
  await expect(panel.getByLabel('Task outcome')).toHaveValue('');
});
