import { expect, test, type Page } from '@playwright/test';

/**
 * The sidebar's agent column in a browser, against the fictional projects in
 * `src/test/msw/sidebar-seed.ts`: each project leads with its standing supervisor, its workers are
 * one line of chips under it, a worker that needs the owner is a row of its own, and finished work
 * is behind "N done". The seed is the fake one, so these are skipped against a deployed instance.
 */

test.skip(!!process.env.E2E_BASE_URL, 'needs the sidebar seed');

/** On a phone the column is the Agents tab; on a desktop it is the sidebar. */
async function openColumn(page: Page, isMobile: boolean) {
  await page.goto('/');
  if (isMobile) await page.getByRole('button', { name: 'Spaces and agents' }).click();
  const column = page.getByTestId('agent-column');
  await expect(column.getByTestId('space-row').first()).toBeVisible();
  return column;
}

test.describe('sidebar', () => {
  test('puts the supervisor first, the workers on one line, and what needs the owner as a row', async ({
    page,
    isMobile
  }) => {
    const column = await openColumn(page, isMobile);
    const widgets = column.getByRole('list', { name: /^widgets/ });

    // The standing supervisor is the primary row, with one short line
    const rows = widgets.getByTestId('agent-row');
    await expect(rows.first()).toContainText('Supervisor');
    await expect(rows.first().getByTestId('agent-meta')).toHaveText('5 working');

    // A worker that needs the owner is emphasised, and says why
    await expect(rows.nth(1)).toContainText('Pick a region for the cache');
    await expect(rows.nth(1).getByTestId('agent-meta')).toContainText(
      'Needs you · Choose eu or us'
    );

    // The rest are chips on one wrapping line, six of them and a count for the others
    const chips = widgets.getByTestId('worker-chip');
    await expect(chips).toHaveCount(6);
    await expect(chips.first()).toHaveAccessibleName('Pick a queue backend, Working');
    await expect(widgets.getByTestId('worker-more')).toHaveText('+2');

    // A chip is short, and the full title is its tooltip
    const retry = widgets.getByRole('button', { name: /^Add a retry button to the task page/ });
    await expect(retry).toContainText('Add a retry');
    await expect(retry).toHaveAttribute('title', /^Add a retry button to the task page · Working/);
  });

  test('keeps finished work behind a quiet count, and a project with nothing active to its supervisor', async ({
    page,
    isMobile
  }) => {
    const column = await openColumn(page, isMobile);
    const widgets = column.getByRole('list', { name: /^widgets/ });

    // Work that finished before the grace period, and cancelled work, are not rows
    await expect(widgets.getByText('Ship the docs')).toHaveCount(0);
    const toggle = widgets.getByTestId('done-toggle');
    await expect(toggle).toHaveText('3 done');
    await toggle.click();
    await expect(widgets.getByTestId('done-row')).toHaveCount(3);
    await expect(widgets.getByTestId('done-row').first()).toContainText('Ship the docs');

    // A project with nothing in flight is its name and its supervisor, and its done work
    const infra = column.getByRole('list', { name: /^infra/ });
    await expect(infra.getByTestId('agent-row')).toHaveCount(1);
    await expect(infra.getByTestId('agent-row')).toContainText('Supervisor');
    await expect(infra.getByTestId('worker-line')).toHaveCount(0);
    await expect(infra.getByTestId('done-toggle')).toHaveText('2 done');
  });

  test('opens a worker from its chip', async ({ page, isMobile }) => {
    const column = await openColumn(page, isMobile);
    const widgets = column.getByRole('list', { name: /^widgets/ });

    await widgets.getByTestId('worker-chip').first().click();
    await expect(page).toHaveURL(/\/sessions\/session-task-sb-/);
  });

  test('walks the chips with the arrow keys, and Enter opens one', async ({ page, isMobile }) => {
    test.skip(isMobile, 'a phone has no keyboard');
    const column = await openColumn(page, false);
    const chips = column.getByRole('list', { name: /^widgets/ }).getByTestId('worker-chip');

    await chips.first().focus();
    await page.keyboard.press('ArrowRight');
    await expect(chips.nth(1)).toBeFocused();
    await page.keyboard.press('Enter');
    await expect(page).toHaveURL(/\/(sessions|tasks)\//);
  });

  test('does not scroll sideways at any width', async ({ page, isMobile }) => {
    const column = await openColumn(page, isMobile);
    await column.getByTestId('worker-more').click();
    const overflow = await column.evaluate((el) => el.scrollWidth - el.clientWidth);
    expect(overflow).toBeLessThanOrEqual(0);
  });
});
