import { test, expect, Locator, Page } from '@playwright/test';

/**
 * expandCard opens a collapsed workspace card and waits for the reveal to
 * finish. The card's panel animates open and the buttons inside it — including
 * "Delete workspace" — travel with it, so a click issued while the transition
 * is still easing out can be dispatched at coordinates the button has already
 * left, and silently hit nothing. Waiting for the animation to settle is what
 * a person does naturally; only an automated click is fast enough to race it.
 */
async function expandCard(card: Locator) {
  await card.locator('.workspace-card-header').click();
  await expect(card).not.toHaveClass(/collapsed/);
  await card.page().waitForTimeout(500);
}

/**
 * My workspaces follows the student's login, not the browser.
 *
 * The list comes from the server (GET /api/student/workspaces), so a student who
 * signs in on another laptop finds their workspaces there. Which workspaces a
 * student gets is decided by the server (see
 * internal/server/student_workspaces_test.go). What is tested here is that the
 * page needs nothing stored in the browser to show them, so the endpoint is
 * mocked: reaching the real thing needs a lab that has finished provisioning
 * against a cluster.
 */
const EMAIL = 'alice@example.com';

const WORKSPACES = [
  {
    lab_id: 'lab-1',
    lab_name: 'devoxx',
    workspace_name: 'ws-alice-go',
    workspace_url: 'https://ws-alice-go.example.com/',
    email: EMAIL,
    template: 'go',
    created_at: '2026-10-06T09:00:00Z',
    deletion_at: '2026-10-06T13:00:00Z',
    ready: true,
    teacher_accessed_at: '',
  },
  {
    lab_id: 'lab-2',
    lab_name: 'snowcamp',
    workspace_name: 'ws-alice-python',
    workspace_url: 'https://ws-alice-python.example.com/',
    email: EMAIL,
    template: 'python',
    created_at: '2026-10-05T09:00:00Z',
    deletion_at: '',
    ready: true,
    teacher_accessed_at: '',
  },
];

async function login(page: Page) {
  await page.goto('/student/login');
  await page.locator('input[type="email"]').fill(EMAIL);
  await page.locator('input[type="password"]').fill('studentpass');
  await page.locator('button[type="submit"]').click();
  await page.waitForLoadState('networkidle');
}

async function mockWorkspaces(page: Page, workspaces: object[], incomplete = false) {
  await page.route('**/api/student/workspaces', route =>
    route.fulfill({ json: { workspaces, incomplete } }),
  );
}

test.describe('My workspaces: listed from the server', () => {
  test('lists the workspaces in a browser that never saved them', async ({ browser }) => {
    // A fresh context stands in for another laptop: no cookie from a previous visit.
    const context = await browser.newContext();
    const page = await context.newPage();
    await login(page);
    await mockWorkspaces(page, WORKSPACES);
    await page.goto('/student/workspaces');

    const cards = page.locator('.workspace-card');
    await expect(cards).toHaveCount(2);
    await expect(cards.nth(0)).toContainText('ws-alice-go');
    await expect(cards.nth(0)).toContainText('devoxx');
    await expect(cards.nth(0)).toContainText('Auto-deletes');
    await expect(cards.nth(1)).toContainText('ws-alice-python');
    await expect(cards.nth(1)).toContainText('snowcamp');
    await expect(page.locator('#workspaces-count')).toHaveText('2 workspaces');
    await expect(cards.nth(0).locator('.workspace-card-open')).toBeVisible();

    const saved = (await context.cookies()).filter(c => c.name.startsWith('workspace_info_'));
    expect(saved).toHaveLength(0);
    await context.close();
  });

  test('does not show a workspace password', async ({ page }) => {
    await login(page);
    await mockWorkspaces(page, WORKSPACES);
    await page.goto('/student/workspaces');

    const card = page.locator('.workspace-card').first();
    await card.locator('.workspace-card-header').click();
    await expect(card.locator('.workspace-card-details')).toContainText('Workspace URL');
    await expect(card).not.toContainText('Password');
    await expect(card).not.toContainText('Encrypt');
  });

  test('invites to request a workspace when there is none', async ({ page }) => {
    await login(page);
    await mockWorkspaces(page, []);
    await page.goto('/student/workspaces');

    await expect(page.locator('.student-empty-state')).toContainText('No workspaces yet');
    await expect(page.locator('#clear-all-btn')).toBeHidden();
  });

  test('says so when a lab could not be reached', async ({ page }) => {
    await login(page);
    await mockWorkspaces(page, [WORKSPACES[0]], true);
    await page.goto('/student/workspaces');

    await expect(page.locator('.workspace-card')).toHaveCount(1);
    await expect(page.locator('#workspaces-list-container .warning-message')).toContainText('could not be reached');
  });

  test('deleting a workspace deletes it and reloads the list', async ({ page }) => {
    await login(page);
    let remaining = [...WORKSPACES];
    await page.route('**/api/student/workspaces', route =>
      route.fulfill({ json: { workspaces: remaining, incomplete: false } }),
    );
    let deleted = '';
    await page.route('**/api/student/workspace/delete', route => {
      deleted = new URLSearchParams(route.request().postData() || '').get('workspace_name') || '';
      remaining = remaining.filter(ws => ws.workspace_name !== deleted);
      return route.fulfill({ json: { success: true, deleted: true } });
    });
    page.on('dialog', dialog => dialog.accept());
    await page.goto('/student/workspaces');

    const card = page.locator('.workspace-card').first();
    await expandCard(card);
    await card.getByRole('button', { name: 'Delete workspace' }).click();

    await expect(page.locator('.workspace-card')).toHaveCount(1);
    expect(deleted).toBe('ws-alice-go');
    await expect(page.locator('.workspace-card')).toContainText('ws-alice-python');
  });
});

// manyWorkspaces builds count workspaces from one template, named ws-<template>-1..n.
function manyWorkspaces(template: string, count: number) {
  return Array.from({ length: count }, (_, i) => ({
    lab_id: `lab-${template}`,
    lab_name: 'devoxx',
    workspace_name: `ws-${template}-${i + 1}`,
    workspace_url: `https://ws-${template}-${i + 1}.example.com/`,
    email: EMAIL,
    template,
    created_at: '2026-10-06T09:00:00Z',
    deletion_at: '',
    ready: true,
    teacher_accessed_at: '',
  }));
}

test.describe('My workspaces: template filter', () => {
  test('lists only the workspaces from the chosen template', async ({ page }) => {
    await login(page);
    await mockWorkspaces(page, WORKSPACES);
    await page.goto('/student/workspaces');

    const chips = page.locator('.workspace-filter-chip');
    await expect(chips).toHaveCount(3);
    await expect(chips.nth(0)).toContainText('All');
    await expect(chips.nth(0)).toHaveAttribute('aria-pressed', 'true');

    await page.locator('.workspace-filter-chip', { hasText: 'python' }).click();

    await expect(page.locator('.workspace-card')).toHaveCount(1);
    await expect(page.locator('.workspace-card')).toContainText('ws-alice-python');
    await expect(page.locator('#workspaces-count')).toHaveText('1 of 2 workspaces');
    await expect(page.locator('.workspace-filter-chip', { hasText: 'python' })).toHaveAttribute('aria-pressed', 'true');
    await expect(chips.nth(0)).toHaveAttribute('aria-pressed', 'false');
  });

  test('counts the workspaces behind each chip', async ({ page }) => {
    await login(page);
    await mockWorkspaces(page, [...manyWorkspaces('go', 3), ...manyWorkspaces('python', 1)]);
    await page.goto('/student/workspaces');

    await expect(page.locator('.workspace-filter-chip', { hasText: 'All' })).toContainText('4');
    await expect(page.locator('.workspace-filter-chip', { hasText: 'go' })).toContainText('3');
    await expect(page.locator('.workspace-filter-chip', { hasText: 'python' })).toContainText('1');
  });

  test('offers no filter when every workspace comes from one template', async ({ page }) => {
    await login(page);
    await mockWorkspaces(page, manyWorkspaces('go', 3));
    await page.goto('/student/workspaces');

    await expect(page.locator('.workspace-card')).toHaveCount(3);
    await expect(page.locator('#workspaces-filter')).toBeHidden();
  });

  test('warns that Delete all also takes the workspaces the filter hides', async ({ page }) => {
    await login(page);
    await mockWorkspaces(page, [...manyWorkspaces('go', 4), ...manyWorkspaces('python', 1)]);
    await page.goto('/student/workspaces');

    await page.locator('.workspace-filter-chip', { hasText: 'python' }).click();
    await expect(page.locator('.workspace-card')).toHaveCount(1);

    let asked = '';
    page.on('dialog', dialog => {
      asked = dialog.message();
      return dialog.dismiss();
    });
    await page.locator('#clear-all-btn').click();

    expect(asked).toContain('all 5 of your workspaces');
    expect(asked).toContain('4 not shown by the current template filter');
    // Dismissed, so nothing was deleted.
    await expect(page.locator('.workspace-card')).toHaveCount(1);
  });

  test('falls back to all workspaces when the filtered template is deleted away', async ({ page }) => {
    await login(page);
    let remaining = [...WORKSPACES];
    await page.route('**/api/student/workspaces', route =>
      route.fulfill({ json: { workspaces: remaining, incomplete: false } }),
    );
    await page.route('**/api/student/workspace/delete', route => {
      const name = new URLSearchParams(route.request().postData() || '').get('workspace_name') || '';
      remaining = remaining.filter(ws => ws.workspace_name !== name);
      return route.fulfill({ json: { success: true, deleted: true } });
    });
    page.on('dialog', dialog => dialog.accept());
    await page.goto('/student/workspaces');

    await page.locator('.workspace-filter-chip', { hasText: 'python' }).click();
    // Assert the filter landed before deleting, so this cannot race into
    // deleting whichever card happened to be first.
    await expect(page.locator('.workspace-card')).toHaveCount(1);
    await expect(page.locator('.workspace-card')).toContainText('ws-alice-python');

    const card = page.locator('.workspace-card').first();
    await expandCard(card);
    await card.getByRole('button', { name: 'Delete workspace' }).click();

    // python is gone, so the list shows what is left rather than an empty page.
    await expect(page.locator('.workspace-card')).toHaveCount(1);
    await expect(page.locator('.workspace-card')).toContainText('ws-alice-go');
    await expect(page.locator('#workspaces-count')).toHaveText('1 workspace');
  });
});

test.describe('My workspaces: pagination', () => {
  test('shows no pager while the list fits on one page', async ({ page }) => {
    await login(page);
    await mockWorkspaces(page, manyWorkspaces('go', 10));
    await page.goto('/student/workspaces');

    await expect(page.locator('.workspace-card')).toHaveCount(10);
    await expect(page.locator('#workspaces-pager')).toBeHidden();
  });

  test('pages a long list ten at a time', async ({ page }) => {
    await login(page);
    await mockWorkspaces(page, manyWorkspaces('go', 12));
    await page.goto('/student/workspaces');

    await expect(page.locator('.workspace-card')).toHaveCount(10);
    await expect(page.locator('.workspace-pager-status')).toHaveText('Showing 1–10 of 12');
    const previous = page.getByRole('button', { name: 'Previous' });
    const next = page.getByRole('button', { name: 'Next' });
    await expect(previous).toBeDisabled();

    await next.click();

    await expect(page.locator('.workspace-card')).toHaveCount(2);
    await expect(page.locator('.workspace-card').first()).toContainText('ws-go-11');
    await expect(page.locator('.workspace-pager-status')).toHaveText('Showing 11–12 of 12');
    await expect(next).toBeDisabled();

    await previous.click();

    await expect(page.locator('.workspace-card')).toHaveCount(10);
    await expect(page.locator('.workspace-card').first()).toContainText('ws-go-1');
  });

  test('choosing a template returns to the first page', async ({ page }) => {
    await login(page);
    await mockWorkspaces(page, [...manyWorkspaces('go', 12), ...manyWorkspaces('python', 3)]);
    await page.goto('/student/workspaces');

    await expect(page.locator('.workspace-pager-status')).toHaveText('Showing 1–10 of 15');
    await page.getByRole('button', { name: 'Next' }).click();
    await expect(page.locator('.workspace-pager-status')).toHaveText('Showing 11–15 of 15');

    await page.locator('.workspace-filter-chip', { hasText: 'python' }).click();

    // 3 workspaces fit on one page, so the pager goes away entirely.
    await expect(page.locator('.workspace-card')).toHaveCount(3);
    await expect(page.locator('#workspaces-pager')).toBeHidden();
    await expect(page.locator('#workspaces-count')).toHaveText('3 of 15 workspaces');
  });
});
