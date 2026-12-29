import { defineConfig } from '@playwright/test';
import suite from './playwright.config';

// One test that fails on purpose, with the settings of the real suite.
// Only scripts/check-browser-evidence.py runs it.
export default defineConfig({ ...suite, testDir: './evidence-probe', projects: suite.projects!.filter(p => p.name === 'chromium') });
