import { test, expect, type Browser, type Page } from '@playwright/test';
import { spawn, type ChildProcess } from 'node:child_process';
import { closeSync, openSync, readFileSync } from 'node:fs';

// The private file that scripts/validate-first-run.py writes and deletes. It
// is how the generated credentials get here: not in arguments or variables.
type Fixture = { server: string[]; env: Record<string, string>; log: string; url: string; backend: string; sha: string; username: string; password: string };
const fixture = (): Fixture => JSON.parse(readFileSync(process.env.KVMC_FIRST_RUN_FIXTURE!, 'utf8'));

let server: ChildProcess | undefined;

async function start(page: Page) {
  const { server: [binary, ...args], env, log, url } = fixture();
  const out = openSync(log, 'a');
  server = spawn(binary, args, { env, stdio: ['ignore', out, out] });
  closeSync(out);
  await expect.poll(async () => {
    expect(server!.exitCode, 'the server ended').toBeNull();
    return page.request.get(`${url}/health`).then(r => r.status(), () => 0);
  }, { timeout: 30_000 }).toBe(200);
}

async function stop() {
  const child = server;
  if (!child || child.exitCode !== null || child.signalCode !== null) return;
  const ended = new Promise(resolve => child.once('exit', (code, signal) => resolve(signal ?? code)));
  child.kill('SIGTERM');
  // Without -graceful-shutdown the signal itself ends the server.
  expect(['SIGTERM', 0]).toContain(await ended);
}

test.afterEach(stop);

const dashboard = (page: Page) => page.getByRole('link', { name: /dashboard/i });
const createButton = (page: Page) => page.getByRole('button', { name: 'Create Admin & Sign In' });

async function signIn(page: Page, username: string, password: string) {
  await page.locator('#login-username').fill(username);
  await page.locator('#login-password').fill(password);
  await page.getByRole('button', { name: 'Sign In', exact: true }).click();
}

/** What a new visitor meets once an administrator exists: no second first run. */
async function expectSetupClosed(browser: Browser, url: string) {
  const visitor = await browser.newContext({ ignoreHTTPSErrors: true });
  const page = await visitor.newPage();
  await page.goto(url);
  await expect(page.getByText('Sign in', { exact: true })).toBeVisible();
  await expect(createButton(page)).toHaveCount(0);
  const second = await visitor.request.post(`${url}/api/auth/register`, { data: { username: 'second-admin', password: 'not-a-real-account' } });
  expect(second.status()).toBe(403);
  expect((await visitor.request.get(`${url}/api/users`)).status()).toBe(401);
  await visitor.close();
}

async function expectOneAdministrator(page: Page, url: string, username: string) {
  const users = await (await page.request.get(`${url}/api/users`)).json();
  expect(users.map((u: { username: string; role_ids: string[] }) => [u.username, u.role_ids])).toEqual([[username, ['role_admin']]]);
}

test('the first administrator is created once and survives a restart', async ({ page, browser }) => {
  const { url, backend, sha, username, password } = fixture();
  await start(page);
  expect(await (await page.request.get(`${url}/api/auth/status`)).json()).toEqual({ has_users: false });

  await test.step('the form refuses incomplete and malformed entries', async () => {
    let sent = 0;
    page.on('request', r => { if (r.url().endsWith('/api/auth/register')) sent++; });
    await page.goto(url);
    await expect(page.getByText('Create Admin Account', { exact: true })).toBeVisible();
    const name = page.locator('#login-username'), email = page.locator('#login-email'), secret = page.locator('#login-password');
    const invalid = (field: typeof name) => field.evaluate((el: HTMLInputElement) => !el.validity.valid);

    await createButton(page).click();
    expect([await invalid(name), await invalid(secret), await invalid(email)]).toEqual([true, true, false]);
    await name.fill('x');
    await secret.fill('short');
    await email.fill('not-an-address');
    await createButton(page).click();
    expect(await invalid(email)).toBe(true);
    await email.fill('');
    await createButton(page).click();
    await expect(page.getByText('Password must be at least 8 characters.')).toBeVisible();
    expect(sent).toBe(0);
    await secret.fill('long-enough');
    await createButton(page).click();
    await expect(page.getByText('username must be at least 2 characters')).toBeVisible();
    expect(sent).toBe(1);
    expect(await (await page.request.get(`${url}/api/auth/status`)).json()).toEqual({ has_users: false });
  });

  await test.step('creating the account signs in and leads through setup to the dashboard', async () => {
    await page.locator('#login-username').fill(username);
    await page.locator('#login-password').fill(password);
    await createButton(page).click();
    await page.waitForURL('**/setup');
    await page.getByRole('button', { name: /^Skip the rest/ }).click();
    await expect(dashboard(page)).toBeVisible();
    await page.reload();
    await expect(dashboard(page)).toBeVisible();
    await expect(page).not.toHaveURL(/setup/);
    await expectOneAdministrator(page, url, username);
    await expectSetupClosed(browser, url);
    const health = await (await page.request.get(`${url}/api/admin/system-health`)).json();
    expect(health.control_plane.detail.git_sha).toBe(sha);
    expect(health.database.detail.type).toBe(backend);
  });

  await test.step('signing out and in again', async () => {
    await page.getByRole('button', { name: /user menu/i }).click();
    await page.getByRole('menuitem', { name: /sign out/i }).click();
    await signIn(page, username, 'not-the-password');
    await expect(page.getByText('invalid credentials')).toBeVisible();
    await signIn(page, username, password);
    await expect(dashboard(page)).toBeVisible();
  });

  await test.step('a restart keeps the account, the session and the finished setup', async () => {
    // Sessions are saved in the background after the answer. stop() kills the
    // server, so one that is a few milliseconds old may not be saved yet.
    await page.waitForTimeout(2_000);
    await stop();
    await start(page);
    await page.goto(url);
    await expect(dashboard(page)).toBeVisible();
    await expect(page).not.toHaveURL(/setup/);
    await expectOneAdministrator(page, url, username);
    await expectSetupClosed(browser, url);
    const again = await (await browser.newContext({ ignoreHTTPSErrors: true })).newPage();
    await again.goto(url);
    await signIn(again, username, password);
    await expect(dashboard(again)).toBeVisible();
  });
});
