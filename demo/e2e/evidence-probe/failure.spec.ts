import { test, expect } from '@playwright/test';
import { createServer } from 'node:http';
import type { AddressInfo } from 'node:net';

// Leaves what a failed test of the real suite leaves: a sign-in with the
// fixture password, a session cookie and an API token, all made up.
test('fails on purpose after signing in', async ({ page }) => {
  const session = process.env.KVMC_PROBE_SESSION!, token = process.env.KVMC_PROBE_TOKEN!;
  const server = createServer((request, response) => {
    if (request.url === '/') response.setHeader('Set-Cookie', `kvm_session=${session}; HttpOnly; Path=/`);
    response.setHeader('Content-Type', request.url === '/token' ? 'application/json' : 'text/html');
    response.end(request.url === '/token' ? JSON.stringify({ token }) : '<label>Password <input type="password"></label>');
  }).listen(0, '127.0.0.1');
  await new Promise(resolve => server.once('listening', resolve));
  const url = `http://127.0.0.1:${(server.address() as AddressInfo).port}`;
  try {
    await page.goto(url);
    await page.getByLabel('Password').fill('demo-password');
    await page.evaluate(() => fetch('/token', { method: 'POST', body: 'demo-password' }).then(r => r.text()));
    expect(await page.title(), `intended failure with ${token}`).toBe('a title this page does not have');
  } finally {
    server.closeAllConnections();
    server.close();
  }
});
