import { expect, test, type Page } from '@playwright/test';

/**
 * The Board in a browser, on its own fake data (`src/test/msw/board-seed.ts`, loaded by
 * `?seed=board` on the first load): what the unit tests cannot check is where the columns sit on a
 * desktop window and on a phone, and that a card is one tap from its task.
 */

/** Reaches the Board the way the owner does: from the left rail, or the phone's bottom bar. */
async function openFromRail(page: Page, mobile: boolean) {
  await page.goto('/inbox?seed=board');
  await page.getByTestId(mobile ? 'tab-board' : 'activity-board').click();
  await expect(page).toHaveURL(/\/board/);
  await expect(page.getByRole('heading', { name: 'Board', level: 1 })).toBeVisible();
}

const top = async (page: Page, name: string) => {
  const box = await page.getByRole('region', { name, exact: true }).boundingBox();
  expect(box).not.toBeNull();
  return box!;
};

test.describe('board', () => {
  test('puts each task in its column, filters, and opens a task', async ({ page }, info) => {
    const mobile = info.project.name === 'mobile';
    await openFromRail(page, mobile);
    // The sidebar, on a wide window, names the same tasks; everything below reads the board's own.
    const board = page.getByTestId('board');

    // Each task sits where its own state puts it.
    const needs = page.getByRole('region', { name: 'Needs you', exact: true });
    await expect(needs.getByText('Pick a queue backend')).toBeVisible();
    await expect(
      needs.getByText('Recommended: Use Postgres with one row per intent')
    ).toBeVisible();
    await expect(needs.getByText('Review the plan for storage')).toBeVisible();
    await expect(needs.getByText('Add a retry button to the task page')).toBeVisible();
    await expect(
      page
        .getByRole('region', { name: 'Working', exact: true })
        .getByText('Migrate the intent table')
    ).toBeVisible();
    const waiting = page.getByRole('region', { name: 'Waiting', exact: true });
    await expect(waiting.getByText('Bump the base image')).toBeVisible();
    await expect(waiting.getByText('Document the backup restore')).toBeVisible();
    await expect(waiting.getByText('Upgrade the ingress controller')).toBeVisible();
    await expect(waiting.getByRole('link', { name: 'PR #40 (opens GitHub)' })).toBeVisible();

    // Wide: the columns sit side by side. Phone: they are stacked sections.
    const [a, b] = [await top(page, 'Needs you'), await top(page, 'Working')];
    if (mobile) {
      expect(b.y).toBeGreaterThan(a.y + a.height - 1);
      expect(Math.abs(a.x - b.x)).toBeLessThan(2);
    } else {
      expect(Math.abs(a.y - b.y)).toBeLessThan(2);
      expect(b.x).toBeGreaterThan(a.x + a.width - 1);
    }

    // Done is closed; opening it shows the last day, and "Show older" the rest.
    const done = page.getByRole('region', { name: 'Done', exact: true });
    await expect(done.getByText('Ship the docs site')).toHaveCount(0);
    await done.getByTestId('board-done-toggle').click();
    await expect(done.getByText('Ship the docs site')).toBeVisible();
    await expect(done.getByText('Clean up the old fixtures')).toHaveCount(0);
    await done.getByRole('button', { name: 'Show older (1)' }).click();
    await expect(done.getByText('Clean up the old fixtures')).toBeVisible();

    // The proof project is on the board until it is filtered out.
    await expect(board.getByText('Proof: push a branch')).toBeVisible();
    await page.getByRole('checkbox', { name: 'Hide test projects' }).check();
    await expect(board.getByText('Proof: push a branch')).toHaveCount(0);
    await expect(page).toHaveURL(/hideTests=true/);

    // One lane per project, and a project filter that narrows to one.
    await page.getByRole('checkbox', { name: 'One lane per project' }).check();
    await expect(board.getByTestId('board-lane')).toHaveCount(3);
    await page.getByRole('combobox', { name: 'Project' }).selectOption({ label: 'acme/infra' });
    await expect(board.getByTestId('board-lane')).toHaveCount(1);
    await expect(board.getByText('Pick a queue backend')).toHaveCount(0);

    // A card is one link to its task.
    await board.getByRole('link', { name: 'Rotate the registry token' }).click();
    await expect(page).toHaveURL(/\/tasks\/task-rotate/);
  });
});
