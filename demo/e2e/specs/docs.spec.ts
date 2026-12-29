import { test, expect } from '@playwright/test';
import { loginAsAdmin } from './_helpers';

// Docs route (v5.14+) plus the v5.35.x scroll-restart + back-to-top
// bits. Verifies the in-app docs render markdown, the sidebar
// navigates between pages, and clip media URLs resolve.

test('docs page renders sidebar tree + page HTML', async ({ page }) => {
  await loginAsAdmin(page);
  await page.goto('/docs');
  // Sidebar shows at least one top-level entry.
  await expect(page.getByRole('link', { name: /overview/i }).first()).toBeVisible();
  // Markdown content has rendered.
  await expect(page.locator('article.docs-prose')).toBeVisible();
});

test('docs media endpoint serves an embedded WebP', async ({ request }) => {
  // Bypass the SPA — hit the API route directly so we don't have to
  // shoot the page DOM. Status 200 + non-trivial body length is
  // enough to prove the embedded asset is reachable.
  const r = await request.get('/api/docs/media/01-login-dashboard.webp');
  expect(r.status()).toBe(200);
  expect(r.headers()['content-type']).toContain('image/webp');
  const body = await r.body();
  expect(body.length).toBeGreaterThan(10_000);
});

test('a link to a section of another page opens that section', async ({ page }) => {
  await loginAsAdmin(page);
  await page.setViewportSize({ width: 1280, height: 400 });
  await page.goto('/docs/migrations');
  await page.locator('article.docs-prose a[href="/docs/troubleshooting#migrations"]').press('Enter'); // the bar of recent tasks may cover it
  await expect(page).toHaveURL(/\/docs\/troubleshooting#migrations$/);
  await expect.poll(() => page.locator('h2#migrations').evaluate(h => Math.abs(h.getBoundingClientRect().top) < 120)).toBe(true);
});

test('a long page has a way back to its top, and the next page starts at the top', async ({ page }) => {
  await loginAsAdmin(page);
  await page.goto('/docs/changelog');
  const title = page.locator('article.docs-prose h1').first();
  const back = page.getByRole('button', { name: 'Back to top' });
  await expect(title).toBeInViewport();
  await expect(back).toHaveCount(0);
  await page.locator('article.docs-prose > *').last().scrollIntoViewIfNeeded();
  await back.click();
  await expect(title).toBeInViewport();
  await expect(back).toHaveCount(0);

  await page.locator('article.docs-prose > *').last().scrollIntoViewIfNeeded();
  await page.locator('aside a[href="/docs/troubleshooting"]').press('Enter');
  await expect(page).toHaveURL(/troubleshooting$/);
  await expect(title).toHaveText(/Troubleshooting/);
  await expect(title).toBeInViewport();
});
