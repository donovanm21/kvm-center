import { test, expect, type Page } from '@playwright/test';
import { loginAsAdmin } from './_helpers';
import { mockGet } from './_queries';

// Every field must say what it is to a screen reader: a label that belongs to
// it, or an ARIA name. A placeholder disappears and does not count.
async function expectNamedFields(page: Page, where: string) {
  const nameless = await page.locator('input, select, textarea').evaluateAll(fields => fields.filter(field => {
    const el = field as HTMLInputElement;
    if (!el.checkVisibility()) return false;  // a switch hides its checkbox by size, and still needs a name
    const byID = (el.getAttribute('aria-labelledby') ?? '').split(/\s+/).map(id => document.getElementById(id)?.textContent ?? '').join('');
    const labels = [...(el.labels ?? [])].map(l => l.textContent ?? '').join('');
    return !(el.getAttribute('aria-label') || byID || labels).trim();
  }).map(el => (el.cloneNode(false) as Element).outerHTML.replace(/ style="[^"]*"/, '').slice(0, 160)));
  expect.soft(nameless, `fields without a name: ${where}`).toEqual([]);
}

/** Waits for the page's own content, or for its fields, before looking. */
async function visit(page: Page, path: string) {
  await page.goto(path);
  await expect(page.getByRole('link', { name: 'Dashboard', exact: true })).toBeVisible();
  await expect(page.getByText(/^Loading/)).toHaveCount(0);
  await expectNamedFields(page, path);
}

const PAGES = {
  main: ['/', '/vms', '/hosts', '/storage', '/snapshots', '/snapshots/policies', '/migrations', '/kvm-tools', '/deployment', '/system-health', '/docs'],
  settings: ['general', 'users', 'groups', 'roles', 'providers', 'tokens', 'tls', 'database', 'backup', 'notifications', 'metrics', 'audit'].map(t => `/settings/${t}`),
};
for (const [group, paths] of Object.entries(PAGES)) {
  test(`fields have names: ${group} pages`, async ({ page }) => {
    await loginAsAdmin(page);
    for (const path of paths) await visit(page, path);
  });
}

test('fields have names: VM and host pages', async ({ page }) => {
  await loginAsAdmin(page);
  const [vm] = await (await page.request.get('/api/vms')).json();
  const [host] = await (await page.request.get('/api/hosts')).json();
  for (const base of [`/vms/${vm.uuid}`, `/hosts/${host.id}`]) {
    await visit(page, base);
    const tabs = await page.locator(`a[href^="${base}/"]`).evaluateAll(links => links.map(a => a.getAttribute('href')!));
    expect(tabs.length).toBeGreaterThan(1);
    for (const path of tabs) await visit(page, path);
  }
});

test('fields have names: dialogs that create something', async ({ page }) => {
  await loginAsAdmin(page);
  for (const [path, open] of [
    ['/vms', '+ Create VM'], ['/snapshots/policies', '+ New policy'], ['/settings/users', '+ Add User'],
    ['/settings/groups', '+ Add Group'], ['/settings/roles', '+ Add Role'], ['/settings/tokens', '+ Create system token'],
  ]) {
    await page.goto(path);
    await page.getByRole('button', { name: open }).click();
    await expect(page.getByLabel(/^(Name|Username)$/).last()).toBeVisible();
    await expectNamedFields(page, `${path} ${open}`);
  }
});

test('fields have names: provider form of every kind', async ({ page }) => {
  await loginAsAdmin(page);
  await page.goto('/settings/providers');
  await page.getByRole('button', { name: '+ Add Provider' }).click();
  const dialog = page.getByRole('dialog');
  for (const kind of ['google', 'oidc', 'saml', 'ldap']) {
    await dialog.getByRole('combobox').first().selectOption(kind);
    const more = dialog.locator('details:not([open]) > summary');
    while (await more.count()) await more.first().click();
    await expectNamedFields(page, `provider ${kind}`);
  }
});

test('fields have names: setup wizard', async ({ page }) => {
  await loginAsAdmin(page);
  await mockGet(page, '**/api/setup/state', { complete: false, has_any_host: false });
  await page.goto('/setup');
  for (const step of ['First hypervisor', 'Notifications', 'Metrics']) {
    await page.getByRole('button', { name: new RegExp(`\\. ${step}$`) }).click();
    const kind = page.getByRole('combobox');
    if (await kind.count()) await kind.first().selectOption({ index: 1 });
    await expectNamedFields(page, `setup ${step}`);
  }
});
