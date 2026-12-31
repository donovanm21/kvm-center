import type { Page } from '@playwright/test';

export const uuid = 'abcdef01-2222-4333-8444-555555555555';

export async function hostReports(page: Page) {
  const [vm] = await (await page.request.get('/api/vms')).json();
  const [host] = await (await page.request.get('/api/hosts')).json();
  const first = { ...vm, uuid, host_id: 'rack-a', name: 'ledger', state: 'stopped' };
  const peer = { ...first, uuid: uuid.toUpperCase(), host_id: 'Rack B #2', name: 'ledger-old', state: 'paused' };
  const inventory = {
    vms: [first, peer],
    hosts: [first, peer].map(v => ({ ...host, id: v.host_id, status: 'online', last_seen: new Date().toISOString() })),
    commands: 0,
  };
  await page.route('**/api/vms', route => route.fulfill({ json: inventory.vms }));
  await page.route('**/api/hosts', route => route.fulfill({ json: inventory.hosts }));
  await page.route('**/api/migrations', route => route.fulfill({ json: [] }));
  await page.route('**/api/command', route => {
    inventory.commands++;
    return route.fulfill({ status: 409, json: { error: 'Unexpected command' } });
  });
  return inventory;
}
