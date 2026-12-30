import { expect, test } from '@playwright/test';
import { loginAsAdmin } from './_helpers';
import { mockGet } from './_queries';

test('host and VM tabs load scoped history from the server', async ({ page }) => {
  await loginAsAdmin(page);
  const { entries } = await (await page.request.get('/api/tasks/recent?limit=200')).json();
  const task = entries.find((e: { vm_uuid?: string; host_id?: string }) => e.vm_uuid && e.host_id);
  expect(task).toBeTruthy();
  for (const [type, field] of [['hosts', 'host_id'], ['vms', 'vm_uuid']]) {
    const id = task[field];
    await page.goto('/' + type + '/' + encodeURIComponent(id));
    const response = page.waitForResponse(r => new URL(r.url()).searchParams.get(field) === id
      && new URL(r.url()).pathname === '/api/tasks/recent');
    await page.getByRole('link', { name: 'Tasks', exact: true }).click();
    const { entries: scoped } = await (await response).json();
    expect(scoped.length).toBeGreaterThan(0);
    expect(scoped.every((row: Record<string, string>) => row[field] === id)).toBe(true);
    const panel = page.getByRole('region', { name: 'Task history' });
    await panel.getByRole('searchbox').fill(task.request_id);
    await expect(panel.locator('tbody tr')).toHaveCount(1);
    await panel.getByRole('button', { name: task.action, exact: true }).press('Enter');
    await expect(page.getByRole('dialog')).toContainText(task.request_id);
    await page.getByRole('button', { name: 'Close', exact: true }).click();
    await expect(page.getByRole('dialog')).toHaveCount(0);
  }
});

test('VM history follows UUID across moves, filters outcomes and refreshes open details', async ({ page }) => {
  await page.clock.install();
  await loginAsAdmin(page);
  const [vm] = await (await page.request.get('/api/vms')).json();
  const task = { vm_uuid: vm.uuid, host_id: 'earlier-host', vm_name: vm.name, request_id: 'req-1',
    submitted_at: '2026-01-02T03:04:05Z', action: 'START', outcome: 'pending',
    last_progress: { progress_pct: 34, phase: 'starting' } };
  const endpoint = await mockGet(page, '**/api/tasks/recent?vm_uuid=*', { entries: [
    task, { ...task, vm_uuid: 'another-uuid', request_id: 'req-2' }, { ...task, vm_uuid: '', request_id: 'req-3' },
  ] });
  await page.goto('/vms/' + encodeURIComponent(vm.uuid) + '/tasks');
  const panel = page.getByRole('region', { name: 'Task history' });
  await expect(panel.locator('tbody tr')).toHaveCount(1);
  await expect(panel).toContainText('earlier-host');
  await expect(panel).toContainText('34% starting');
  await panel.getByRole('combobox', { name: 'Task outcome' }).selectOption('failed');
  await expect(panel).toContainText('No tasks match');
  await panel.getByRole('combobox', { name: 'Task outcome' }).selectOption('');
  await panel.getByRole('button', { name: 'START' }).click();
  endpoint.json = { entries: [{ ...task, outcome: 'failed', message: 'Storage unavailable' }] };
  await page.clock.fastForward(11000);
  await expect(page.getByRole('dialog')).toContainText('Storage unavailable');
  await page.keyboard.press('Escape');
  await panel.getByRole('searchbox').fill('storage');
  await expect(panel.locator('tbody tr')).toHaveCount(1);
});

test('a host history failure is distinct from an empty history and can be retried', async ({ page }) => {
  await loginAsAdmin(page);
  const [host] = await (await page.request.get('/api/hosts')).json();
  const endpoint = await mockGet(page, '**/api/tasks/recent?host_id=*', { entries: [] });
  endpoint.status = 503;
  await page.goto('/hosts/' + encodeURIComponent(host.id) + '/tasks');
  const panel = page.getByRole('region', { name: 'Task history' });
  await expect(panel).toContainText('Task history unavailable');
  await expect(panel).not.toContainText('No visible tasks');
  endpoint.status = 200;
  await panel.getByRole('button', { name: 'Refresh', exact: true }).click();
  await expect(panel).toContainText('No visible tasks');
});
