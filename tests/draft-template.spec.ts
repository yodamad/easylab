import { test, expect, Page } from '@playwright/test';

/**
 * Draft workspace templates.
 *
 * A draft template is hidden from students: an admin marks it as one when
 * creating it, trials it from the lab page, then publishes it. Which templates
 * a student is allowed to see is decided server-side and pinned there (see
 * internal/server/draft_templates_test.go) — a draft never reaches
 * /api/student/labs/templates, and is stripped from /api/student/labs too.
 *
 * What is tested here is the part only a browser can show: that the wizard
 * offers the option and says what it means, and that the student picker copes
 * with a lab whose every template is still a draft and so has nothing to offer.
 * The lab-detail card's Draft badge, "Try it" and "Publish to students" need a
 * lab that has finished provisioning against a real cluster, which is out of
 * reach here for the same reason the template-editor drawer is.
 */

test.describe('Draft templates: the create-lab wizard', () => {
  test.beforeEach(async ({ page }) => {
    await page.goto('/login');
    await page.locator('input[type="password"]').fill('testpassword');
    await page.locator('button[type="submit"]').click();
    await page.waitForLoadState('networkidle');

    await page.goto('/admin');
    // Straight to the template step — the infrastructure steps in front of it
    // have their own specs.
    await page.evaluate(() => {
      (window as any).wizard.currentStep = 6;
      (window as any).wizard.updateUI();
    });
    await expect(page.locator('.wizard-step[data-step="6"]')).toBeVisible();
    await page.locator('#templates-mode-form').click();
    await expect(page.locator('#templates-form-mode')).toBeVisible();
  });

  test('offers the draft option, checked, so a new template is not published by default', async ({ page }) => {
    const draft = page.locator('#templates-form-mode [name="template_0_draft"]');
    await expect(draft).toHaveCount(1);
    await expect(draft).toBeChecked();
    await expect(draft).toHaveValue('true');
  });

  test('the summary says a draft reaches no student', async ({ page }) => {
    const summary = page.locator('#templates-form-mode .ws-summary-lines');
    const draftLine = summary.locator('li', { hasText: 'no student sees this template' });

    await expect(draftLine).toHaveCount(1);

    await page.locator('#templates-form-mode [name="template_0_draft"]').uncheck();
    await expect(draftLine).toHaveCount(0);

    await page.locator('#templates-form-mode [name="template_0_draft"]').check();
    await expect(draftLine).toHaveCount(1);
  });

  test('a starting-point preset keeps the template a draft', async ({ page }) => {
    await page.locator('.ws-preset[data-preset-id="workshop-database"]').click();
    await expect(page.locator('#templates-form-mode [name="template_0_draft"]')).toBeChecked();
  });

  test('a template added after the first starts as a draft too', async ({ page }) => {
    await page.locator('#btn-add-template').click();
    await expect(page.locator('#templates-form-mode [name="template_1_draft"]')).toBeChecked();
  });

  test('the draft choice survives a switch to the YAML editor', async ({ page }) => {
    await page.locator('#templates-form-mode [name="template_0_name"]').fill('unreleased');
    await page.locator('#templates-form-mode [name="template_0_draft"]').check();

    await page.locator('#templates-mode-yaml').click();
    await expect(page.locator('#templates-yaml-mode')).toBeVisible();

    // The YAML is seeded from the form, and WorkspaceTemplate's json tags are
    // the schema, so the flag comes through under its own key.
    await expect(page.locator('#templates_yaml')).toHaveValue(/draft:\s*true/);
  });
});

test.describe('Draft templates: the student picker', () => {
  async function mockPicker(page: Page, labs: unknown[], templates: unknown[]) {
    await page.route('**/api/student/labs', route => route.fulfill({ json: labs }));
    await page.route('**/api/student/labs/templates?*', route => route.fulfill({ json: templates }));
  }

  test.beforeEach(async ({ page }) => {
    await page.goto('/student/login');
    await page.locator('input[type="email"]').fill('alice@example.com');
    await page.locator('input[type="password"]').fill('studentpass');
    await page.locator('button[type="submit"]').click();
    await page.waitForLoadState('networkidle');
  });

  // A lab with no template a student may see is dropped from /api/student/labs
  // server-side, unless the student already owns a workspace there — so what a
  // student normally sees is no lab at all, not a lab with an empty picker.
  test('a lab whose every template is a draft is not offered', async ({ page }) => {
    await mockPicker(page, [], []);
    await page.goto('/student/dashboard');

    await expect(page.locator('#lab-tiles .template-tile')).toHaveCount(0);
    await expect(page.locator('#submit-btn')).toBeDisabled();
  });

  // The case a student who owns a workspace on the lab does reach: the lab is
  // still listed, but every template on it has gone back to being a draft.
  test('a listed lab with no visible template says so and cannot be submitted', async ({ page }) => {
    await mockPicker(page, [{ id: 'lab-1', config: { stack_name: 'devoxx' } }], []);
    await page.goto('/student/dashboard');

    await expect(page.locator('#template-tiles .template-tile')).toHaveCount(0);
    await expect(page.locator('#template-tiles')).toContainText('No templates available for this lab.');
    await expect(page.locator('#submit-btn')).toBeDisabled();
  });

  test('only the published templates of a lab are offered', async ({ page }) => {
    // The draft is absent from the response because the server dropped it; the
    // picker simply never learns it exists.
    await mockPicker(
      page,
      [{ id: 'lab-1', config: { stack_name: 'devoxx' } }],
      [{ id: 'python', name: 'python' }],
    );
    await page.goto('/student/dashboard');

    const tiles = page.locator('#template-tiles .template-tile');
    await expect(tiles).toHaveCount(1);
    await expect(tiles).toContainText('python');
    await expect(page.locator('#template-tiles')).not.toContainText('unreleased');
    await expect(page.locator('#submit-btn')).toBeEnabled();
  });
});
