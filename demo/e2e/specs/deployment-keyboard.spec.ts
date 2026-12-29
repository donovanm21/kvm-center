import { test, expect } from '@playwright/test';
import { loginAsAdmin } from './_helpers';

// The operating system of an install snippet can be chosen with the keyboard
// alone (issue #137). Nothing is copied or run.

for (const [card, first, second, text] of [
  ['KVM Tools (Guest VM Daemon)', 'RHEL / Rocky', 'Windows (PowerShell)', 'elevated PowerShell prompt'],
  ['KVM Center Agent (Hypervisor)', 'RHEL / Rocky', 'Debian / Ubuntu', 'sudo ufw allow 8081/tcp'],
] as const) {
  test(`${card}: choose the snippet with the keyboard`, async ({ page }) => {
    await loginAsAdmin(page);
    await page.goto('/deployment');
    const choices = page.getByRole('group', { name: `Operating system for ${card}` });
    const other = choices.getByRole('button', { name: second });
    await expect(choices.getByRole('button', { name: first })).toHaveAttribute('aria-pressed', 'true');
    await expect(page.getByText(text)).toHaveCount(0);

    await choices.getByRole('button').first().focus();
    for (let i = 0; i < 4 && !(await other.evaluate(e => e === document.activeElement)); i++) await page.keyboard.press('Tab');
    await expect(other).toBeFocused();
    expect(await other.evaluate(e => getComputedStyle(e).outlineStyle)).toBe('solid');
    await page.keyboard.press('Enter');
    await expect(other).toHaveAttribute('aria-pressed', 'true');
    await expect(page.getByText(text)).toBeVisible();

    await page.keyboard.press('Shift+Tab');
    await page.keyboard.press('Space');
    await expect(page.getByText(text)).toHaveCount(0);
  });
}
