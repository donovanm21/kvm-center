import { test, expect, type Page, type Route } from '@playwright/test';
import { loginAsAdmin } from './_helpers';

// The backup button reports what the server answered (issue #133). Only
// harmless fixture bytes are downloaded; the real endpoint is never called.

async function requestBackup(page: Page, answer: (route: Route, id: string) => Promise<void>) {
  await page.clock.install();
  await loginAsAdmin(page);
  const ids: string[] = [];
  await page.route(/\/api\/admin\/backup(\?.*)?$/, route => {
    ids.push(new URL(route.request().url()).searchParams.get('download') ?? '');
    return answer(route, ids[ids.length - 1]);
  });
  await page.goto('/settings/backup');
  await page.getByRole('button', { name: 'Download backup' }).click();
  await expect.poll(() => ids.length).toBe(1);
}
const claim = /is sending the backup|download started/;

test('an accepted download is confirmed by the server', async ({ page }) => {
  let send!: () => void;
  const held = new Promise<void>(resolve => { send = resolve; });
  const download = page.waitForEvent('download');
  await requestBackup(page, async (route, id) => {
    await held;
    await page.context().addCookies([{ name: `kvmc_backup_${id}`, value: 'started', url: new URL('/', page.url()).href }]);
    await route.fulfill({ contentType: 'application/gzip', body: 'fixture bytes',
      headers: { 'Content-Disposition': 'attachment; filename="fixture.tar.gz"' } });
  });
  // Nothing is claimed before the answer.
  await expect(page.getByRole('button', { name: 'Preparing…' })).toBeDisabled();
  await page.clock.runFor(5000);
  await expect(page.getByText(claim)).toHaveCount(0);
  await expect(page.getByRole('button', { name: 'Preparing…' })).toBeDisabled();
  send();
  await page.clock.runFor(1000);
  await expect(page.getByText(claim)).toBeVisible();
  expect((await download).suggestedFilename()).toBe('fixture.tar.gz');
  await expect(page.getByRole('button', { name: 'Download backup' })).toBeEnabled();
});

for (const [name, answer, reason] of [
  ['a server error', (route: Route) => route.fulfill({ status: 500, json: { error: 'collect backup material: synthetic' } }), 'collect backup material: synthetic'],
  ['an expired session', (route: Route) => route.fulfill({ status: 401, json: { error: 'authentication required' }, headers: { 'X-Frame-Options': 'DENY' } }), 'You may be signed out'],
  ['a missing permission', (route: Route) => route.fulfill({ status: 403, json: { error: 'missing permission' }, headers: { 'X-Frame-Options': 'DENY' } }), 'lack the permission'],
  ['a lost connection', (route: Route) => route.abort(), 'could not be reached'],
] as const) {
  test(`${name} is reported, and the page stays`, async ({ page }) => {
    await requestBackup(page, answer);
    await expect(page.getByText(`No backup was downloaded: `)).toContainText(reason);
    await expect(page.getByText(claim)).toHaveCount(0);
    await expect(page).toHaveURL(/\/settings\/backup$/);
    await expect(page.getByRole('button', { name: 'Download backup' })).toBeEnabled();
  });
}

test('no answer is not reported as a success', async ({ page }) => {
  await requestBackup(page, () => new Promise(() => {}));
  await page.clock.runFor(121_000);
  await expect(page.getByText(/^No answer from the server yet/)).toBeVisible();
  await expect(page.getByText(claim)).toHaveCount(0);
});
