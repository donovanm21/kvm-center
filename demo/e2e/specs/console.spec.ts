import { createCipheriv, randomBytes } from 'node:crypto';
import { test, expect, type Page } from '@playwright/test';
import { loginAsAdmin } from './_helpers';

// The console page with a VM's VNC server played by the test: just enough of
// RFB 3.8 (RFC 6143) to answer the handshake of noVNC.

/** The answer of RFC 6143 7.2.2: DES with the bits of each key byte turned round. */
function vncAnswer(password: string, challenge: Buffer) {
  const key = Buffer.alloc(8);
  key.write(password, 'latin1');
  for (let i = 0; i < 8; i++) key[i] = parseInt(key[i].toString(2).padStart(8, '0').split('').reverse().join(''), 2);
  const des = createCipheriv('des-ede3-ecb', Buffer.concat([key, key, key]), null).setAutoPadding(false);
  return Buffer.concat([des.update(challenge), des.final()]);
}

/** Plays the VM's display. Returns the connections that got to a picture. */
async function playDisplay(page: Page, password?: string) {
  const display = { pictures: 0, drop: () => {} };
  await page.routeWebSocket('**/api/console-ws/hv1/web', ws => {
    const challenge = randomBytes(16);
    const text = (value: string) => Buffer.concat([Buffer.from([0, 0, 0, value.length]), Buffer.from(value)]);
    const start = () => ws.send(Buffer.from([0, 0, 0, 0]));
    const steps = [
      () => ws.send(Buffer.from([1, password === undefined ? 1 : 2])), // after the version: None or VNC authentication
      () => password === undefined ? start() : ws.send(challenge),
      ...(password === undefined ? [] : [(answer: Buffer) => {
        if (answer.equals(vncAnswer(password, challenge))) return start();
        ws.send(Buffer.concat([Buffer.from([0, 0, 0, 1]), text('Authentication failed')]));
        ws.close();
      }]),
      () => { // after ClientInit: 64x48, 32 bits
        ws.send(Buffer.concat([Buffer.from([0, 64, 0, 48, 32, 24, 0, 1, 0, 255, 0, 255, 0, 255, 16, 8, 0, 0, 0, 0]), text('web')]));
        display.pictures++;
      },
    ];
    display.drop = () => { ws.close(); };
    ws.onMessage(message => steps.shift()?.(Buffer.from(message as Buffer)));
    ws.send(Buffer.from('RFB 003.008\n'));
  });
  // noVNC looks for the methods of a socket right on its prototype; those of
  // Playwright's stand-in are one level higher.
  await page.addInitScript(() => {
    const own = WebSocket.prototype;
    const inherited = Object.getOwnPropertyDescriptors(Object.getPrototypeOf(own));
    for (const [name, value] of Object.entries(inherited)) if (!Object.hasOwn(own, name)) Object.defineProperty(own, name, value);
  });
  return display;
}

/** Signs in and cuts off every other server. */
async function openConsole(page: Page) {
  await loginAsAdmin(page);
  const elsewhere: string[] = [];
  const origin = new URL(page.url()).origin;
  await page.route(url => url.origin !== origin && url.protocol.startsWith('http'), route => {
    elsewhere.push(route.request().url());
    return route.abort();
  });
  await page.goto('/api/console/hv1/web');
  return elsewhere;
}

test('the console works without any other server', async ({ page }) => {
  const display = await playDisplay(page);
  const elsewhere = await openConsole(page);
  await expect(page.locator('#overlay')).toBeHidden();
  await expect(page.locator('#screen canvas')).toBeVisible();
  expect(display.pictures).toBe(1);
  expect(elsewhere).toEqual([]);
});

test('the console asks for the VNC password of the VM, and only once', async ({ page }) => {
  const display = await playDisplay(page, 'right');
  await openConsole(page);
  const password = page.getByLabel('VNC password');
  await expect(password).toBeFocused();
  await password.fill('wrong');
  await password.press('Enter');
  await expect(page.getByRole('alert')).toContainText('Authentication failed');
  await expect(password).toBeVisible();
  await password.fill('right');
  await page.getByRole('button', { name: 'Connect' }).click();
  await expect(page.locator('#overlay')).toBeHidden();
  expect(display.pictures).toBe(1);

  display.drop();
  await expect.poll(() => display.pictures).toBe(2);
  await expect(page.locator('#overlay')).toBeHidden();
});
