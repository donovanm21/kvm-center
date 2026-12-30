import { test as base } from '@playwright/test';

export { expect } from '@playwright/test';

// For specs whose mocks ask the server (route.fetch). The page may reload its
// lists in the moment a test ends. Without this, the closing page breaks off
// the mock's request, and Playwright reports that as a failure of the test.
export const test = base.extend<{ mocksEnd: void }>({
  mocksEnd: [async ({ page }, use) => {
    await use();
    await page.unrouteAll({ behavior: 'ignoreErrors' });
  }, { auto: true }],
});
