import type { Page } from '@playwright/test';

// One GET endpoint answered by the test: change `status`, `json` or `hold`
// between requests. Nothing reaches the demo server.
export interface Endpoint { status: number; json: unknown; hold: Promise<void> | null }

export async function mockGet(page: Page, url: string | RegExp, json: unknown): Promise<Endpoint> {
  const state: Endpoint = { status: 200, json, hold: null };
  await page.route(url, async route => {
    if (route.request().method() !== 'GET') return route.fallback();
    await state.hold;
    await route.fulfill(state.status === 200
      ? { json: state.json }
      : { status: state.status, json: { error: 'Synthetic unavailable' } });
  });
  return state;
}

/** Holds the endpoint's answers until the returned function is called. */
export function holdAnswers(endpoint: Endpoint): () => void {
  let release!: () => void;
  endpoint.hold = new Promise<void>(resolve => { release = resolve; });
  return () => { endpoint.hold = null; release(); };
}

/**
 * Lets loaded data go stale and reconnects, which makes every open query
 * reload. Needs page.clock.install() before the page is opened.
 */
export async function refreshQueries(page: Page) {
  await page.clock.fastForward(6 * 60_000);
  await page.evaluate(() => {
    window.dispatchEvent(new Event('offline'));
    window.dispatchEvent(new Event('online'));
  });
  await page.clock.runFor(2000); // a failed query retries once, after a second
}
