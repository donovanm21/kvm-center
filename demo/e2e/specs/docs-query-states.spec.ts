import { test, expect } from '@playwright/test';
import { loginAsAdmin } from './_helpers';
import { holdAnswers, mockGet, refreshQueries } from './_queries';

// The documentation list says when it could not be loaded (issue #141).

const tree = [{ slug: 'overview', title: 'Fixture page', section: 'Fixture', order: 1 }];

test('a failed page list is reported beside the page and can be retried', async ({ page }) => {
  await loginAsAdmin(page);
  const api = await mockGet(page, '**/api/docs/tree', tree);
  api.status = 503;
  await page.goto('/docs/overview');
  await expect(page.getByText('The list of pages failed to load.')).toBeVisible();
  await expect(page.locator('article.docs-prose')).toBeVisible();
  await expect(page.getByText('No pages.')).toHaveCount(0);
  api.status = 200;
  await page.getByRole('button', { name: 'Retry' }).click();
  await expect(page.getByRole('link', { name: 'Fixture page' })).toBeVisible();
  await expect(page.getByText('The list of pages failed to load.')).toHaveCount(0);
});

test('a slow list is loading, an empty one says so', async ({ page }) => {
  await loginAsAdmin(page);
  const api = await mockGet(page, '**/api/docs/tree', []);
  const release = holdAnswers(api);
  try {
    await page.goto('/docs/overview');
    await expect(page.locator('aside').getByText('Loading…', { exact: true })).toBeVisible();
    await expect(page.getByText('No pages.')).toHaveCount(0);
  } finally { release(); }
  await expect(page.getByText('No pages.')).toBeVisible();
});

test('a failed refresh keeps the links', async ({ page }) => {
  await page.clock.install();
  await loginAsAdmin(page);
  const api = await mockGet(page, '**/api/docs/tree', tree);
  await page.goto('/docs/overview');
  await expect(page.getByRole('link', { name: 'Fixture page' })).toBeVisible();
  api.status = 503;
  await refreshQueries(page);
  await expect(page.getByText('The list of pages could not be refreshed.')).toBeVisible();
  await expect(page.getByRole('link', { name: 'Fixture page' })).toBeVisible();
});
