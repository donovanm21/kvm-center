import { test, expect, type Page, type Route } from '@playwright/test';
import { loginAsAdmin } from './_helpers';

// The setup wizard moves on only after the server confirmed a save (issue
// #140). The mocked settings endpoints accept what the server accepts: PUT.

type Reply = (route: Route) => Promise<void>;
const ok: Reply = route => route.fulfill({ json: { status: 'ok' } });
const TYPES = ['host.offline', 'vm.crashed'];

async function wizard(page: Page, step: string) {
  await loginAsAdmin(page);
  const server = { save: ok, saved: [] as any[], complete: ok, config: { channels: [], event_types: {} } as any };
  await page.route('**/api/setup/state', route => route.fulfill({ json: { complete: false, has_any_host: true } }));
  await page.route('**/api/setup/complete', route => server.complete(route));
  await page.route(/\/api\/settings\/(notifications|metrics)$/, async route => {
    const request = route.request();
    if (request.method() === 'GET') return route.fulfill({ json: { config: server.config, all_types: TYPES } });
    if (request.method() !== 'PUT') return route.fulfill({ status: 405, json: { error: 'GET / PUT only' } });
    server.saved.push(request.postDataJSON());
    await server.save(route);
  });
  await page.goto('/setup');
  await page.getByRole('button', { name: new RegExp(`\\. ${step}$`) }).click();
  return server;
}

const failures: [string, Reply][] = [
  ['a refusal', route => route.fulfill({ status: 403, json: { error: 'missing permission' } })],
  ['a server error', route => route.fulfill({ status: 503, json: { error: 'unavailable' } })],
  ['a lost connection', route => route.abort()],
];
const steps = {
  Notifications: {
    fill: async (page: Page) => {
      await page.getByRole('combobox').selectOption('slack');
      await page.getByPlaceholder('https://…').fill('https://hooks.fixture/x');
    },
    kept: (page: Page) => expect(page.getByPlaceholder('https://…')).toHaveValue('https://hooks.fixture/x'),
    here: 'Forward host + VM state changes', next: 'Ship host / VM telemetry',
  },
  Metrics: {
    fill: async (page: Page) => {
      await page.getByLabel('InfluxDB URL').fill('http://influx.fixture');
      await page.getByLabel('Org').fill('fixture');
      await page.getByLabel('Token').fill('synthetic');
    },
    kept: (page: Page) => expect(page.getByLabel('Token')).toHaveValue('synthetic'),
    here: 'Ship host / VM telemetry', next: 'Click below to finish the wizard',
  },
};

for (const [name, step] of Object.entries(steps)) {
  test(`${name}: failures keep the step and the entries, success moves on`, async ({ page }) => {
    const server = await wizard(page, name);
    await step.fill(page);
    const save = page.getByRole('button', { name: 'Save & next →' });
    for (const [, reply] of failures) {
      server.save = reply;
      const before = server.saved.length;
      await save.click();
      await expect.poll(() => server.saved.length).toBe(before + 1);
      await expect(page.getByRole('alert')).toContainText('Not saved: ');
      await expect(page.getByText(step.here)).toBeVisible();
      await step.kept(page);
    }

    let release!: () => void;
    const answered = new Promise<void>(resolve => { release = resolve; });
    server.save = async route => { await answered; await ok(route); };
    const before = server.saved.length;
    await save.click();
    await expect(page.getByRole('button', { name: 'Saving…' })).toBeDisabled();
    await expect(page.getByText(step.here)).toBeVisible();
    release();
    await expect(page.getByText(step.next)).toBeVisible();
    expect(server.saved.length).toBe(before + 1);
  });
}

test('the saved webhook is one the server can deliver to, and keeps other channels', async ({ page }) => {
  const server = await wizard(page, 'Notifications');
  const other = { id: 'ch_1', name: 'other', kind: 'webhook', enabled: true, webhook_url: 'https://other.fixture', webhook_secret: '********' };
  server.config = { channels: [other, { id: 'ch_2', kind: 'webhook', webhook_url: 'https://hooks.fixture/x' }], event_types: {} };
  await steps.Notifications.fill(page);
  await page.getByRole('button', { name: 'Save & next →' }).click();
  await expect(page.getByText(steps.Notifications.next)).toBeVisible();
  expect(server.saved[0].channels).toEqual([other, expect.objectContaining(
    { kind: 'webhook', enabled: true, webhook_url: 'https://hooks.fixture/x', webhook_format: 'slack' })]);
  expect(server.saved[0].event_types).toEqual({ 'host.offline': true, 'vm.crashed': true });
});

test('skipping saves nothing, and a failed finish is reported', async ({ page }) => {
  const server = await wizard(page, 'Notifications');
  await page.getByRole('button', { name: 'Skip →' }).click();
  await page.getByRole('button', { name: 'Skip →' }).click();
  expect(server.saved).toEqual([]);
  server.complete = failures[1][1];
  await page.getByRole('button', { name: 'Open the dashboard →' }).click();
  await expect(page.getByRole('alert')).toContainText('Setup could not be finished: ');
  await expect(page.getByRole('button', { name: 'Open the dashboard →' })).toBeEnabled();
});

test('the wizard hides an enrolment token when the host ID changes', async ({ page }) => {
  await wizard(page, 'First hypervisor');
  await page.route('**/api/ca/enroll', route => route.fulfill({ json: { enroll_token: 'enroll_fixture' } }));
  const host = page.getByLabel('Hypervisor host ID (FQDN)');
  await host.fill('one.fixture');
  await page.getByRole('button', { name: 'Mint enrollment token' }).click();
  const command = page.locator('pre', { hasText: 'enroll_fixture' });
  await expect(command).toContainText('/downloads/install.sh | sudo bash -s --');
  await expect(command).toContainText('--mode agent');
  await host.fill('two.fixture'); // the token would be refused for this host
  await expect(command).toHaveCount(0);
});

for (const [step, link, path] of [
  ['Notifications', 'Settings → Notifications', '/settings/notifications'],
  ['Metrics', 'Settings → Metrics', '/settings/metrics'],
  ['Done', 'Read the operator guide', '/docs/getting-started'],
]) {
  test(`the link in ${step} finishes the setup and opens its page`, async ({ page }) => {
    const server = await wizard(page, step);
    let done = false;
    await page.route('**/api/setup/state', route => route.fulfill({ json: { complete: done, has_any_host: true } }));
    server.complete = route => { done = true; return ok(route); };
    await page.getByRole('link', { name: link }).click();
    await expect(page.getByRole('link', { name: 'Hosts', exact: true }).first()).toBeVisible();
    await expect(page).toHaveURL(new RegExp(`${path}$`));
    expect(done).toBe(true);
  });
}

test('a wizard link stays on the step when the setup cannot be finished', async ({ page }) => {
  const server = await wizard(page, 'Done');
  server.complete = failures[1][1];
  await page.getByRole('link', { name: 'Schedule backups' }).click();
  await expect(page.getByRole('alert')).toContainText('Setup could not be finished: ');
  await expect(page).toHaveURL(/\/setup$/);
});
