import { expect, test, type Locator, type Page } from '@playwright/test';

/**
 * The main-thread chat in a browser. These are the checks the unit tests cannot make: what the page
 * lays out and where it scrolls.
 *
 * By default the page runs against the e2e seed's chat backend (`src/test/msw/e2e-seed.ts`), where
 * the thread already holds a long conversation and every turn ends a few seconds after the send with
 * the same answer. With `E2E_BASE_URL` the same specs run against a deployed instance and a real
 * agent (web/README.md, "Browser tests"); the specs that need the seeded requests are skipped then.
 */

const deployed = !!process.env.E2E_BASE_URL;

/** What every seeded turn replies (ANSWER in the seed). A real agent's reply is whatever it is. */
const ANSWER = 'The workspace holds a README, a server and a web app, and both files read fine.';

/** The message that starts a turn. */
const ASK = deployed
  ? (process.env.E2E_PROMPT ?? 'Answer in one short sentence: what is two plus two?')
  : 'list the workspace';

const conversation = (page: Page) => page.getByRole('log', { name: 'Conversation' });

/** The owner's messages, newest last. */
const questions = (page: Page) => conversation(page).getByRole('article', { name: /^You,/ });

/** The agent's stored replies, newest last; the turn still running is not one of them. */
const replies = (page: Page) =>
  conversation(page).getByRole('article', { name: /^(claude|codex|agent), (?!working)/ });

const sendButton = (page: Page) => page.getByRole('button', { name: 'Send message', exact: true });

/** Opens the chat and waits until the thread has loaded and the composer takes input. */
async function open(page: Page, path = '/') {
  await page.goto(path);
  await expect(page.getByRole('textbox', { name: 'Message' })).toBeEnabled();
}

/** Sends `text` and waits for the turn's reply to land. Returns the reply. */
async function ask(page: Page, text = ASK): Promise<Locator> {
  const before = await replies(page).count();
  await page.getByRole('textbox', { name: 'Message' }).fill(text);
  await sendButton(page).click();
  await expect(questions(page).last()).toContainText(text);
  await expect
    .poll(() => replies(page).count(), { timeout: deployed ? 180_000 : 30_000 })
    .toBeGreaterThan(before);
  return replies(page).last();
}

/** The top edge of each element, for a layout check that does not depend on scrolling. */
async function tops(...els: Locator[]) {
  return Promise.all(
    els.map(async (el) => {
      const box = await el.boundingBox();
      expect(box).not.toBeNull();
      return box!.y;
    })
  );
}

test.describe('main thread', () => {
  test('shows the reply after the question that asked for it', async ({ page }) => {
    await open(page);
    const answer = await ask(page);
    if (!deployed) await expect(answer).toContainText(ANSWER);
    const [q, a] = await tops(questions(page).last(), answer);
    expect(q).toBeLessThan(a);
  });

  test('keeps the newest reply in view when a tall request follows the thread', async ({
    page
  }) => {
    // `?hitl=request` puts a pending approval card after the conversation.
    await open(page, deployed ? '/' : '/?hitl=request');
    const list = page.getByTestId('message-list');
    if (!deployed) {
      await expect(
        page
          .getByTestId('thread-requests')
          .getByRole('button', { name: /approve/i })
          .first()
      ).toBeVisible();
      // The conversation is long enough to scroll, or this proves nothing.
      expect(await list.evaluate((el) => el.scrollHeight - el.clientHeight)).toBeGreaterThan(200);
    }

    const answer = await ask(page);
    await expect(answer).toBeVisible();
    // Visible means inside the thread's own frame, which is not the window's.
    await expect
      .poll(async () => {
        const [reply, frame] = await Promise.all([answer.boundingBox(), list.boundingBox()]);
        return reply && frame
          ? reply.y >= frame.y - 1 && reply.y + reply.height <= frame.y + frame.height + 1
          : false;
      })
      .toBe(true);
  });

  test.describe('seeded requests', () => {
    test.skip(deployed, 'needs the seeded chat backend and requests');

    test('attaches a screenshot pasted from the clipboard, as a removable thumbnail', async ({
      page
    }) => {
      await open(page);
      const box = page.getByRole('textbox', { name: 'Message' });
      // A screenshot on the clipboard: an image file in the paste event, as Cmd+V gives it.
      const paste = () =>
        box.evaluate((el) => {
          const png = Uint8Array.from(
            atob(
              'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR4nGP4z8DwHwAFAAH/q842iQAAAABJRU5ErkJggg=='
            ),
            (c) => c.charCodeAt(0)
          );
          const data = new DataTransfer();
          data.items.add(new File([png], 'shot.png', { type: 'image/png' }));
          el.dispatchEvent(
            new ClipboardEvent('paste', { clipboardData: data, bubbles: true, cancelable: true })
          );
        });
      await paste();
      const thumbnail = page.getByTestId('composer-image-thumbnail');
      await expect(thumbnail).toBeVisible();
      // It can be taken back out before sending.
      await page.getByTestId('composer-image-remove').click();
      await expect(thumbnail).toHaveCount(0);

      await paste();
      await expect(thumbnail).toBeVisible();
      await box.fill('what is in this screenshot?');
      await sendButton(page).click();
      await expect(thumbnail).toHaveCount(0);
      const sent = questions(page).last();
      await expect(sent).toContainText('what is in this screenshot?');
      await expect(sent.getByTestId('message-image')).toHaveCount(1);
    });

    test('draws a request decided before the page opened as one closed line', async ({ page }) => {
      await open(page, '/?hitl=decided');
      const decided = page.getByTestId('hitl-decided');
      const toggle = decided.getByRole('button').first();
      await expect(toggle).toHaveAttribute('aria-expanded', 'false');
      await expect(toggle).toContainText(/Approved: tool\.a; Rejected: tool\.b · \dd ago/);
      await expect(page.getByTestId('hitl-receipt')).toHaveCount(0);

      // A tap opens the full card.
      await toggle.click();
      await expect(toggle).toHaveAttribute('aria-expanded', 'true');
      await expect(page.getByTestId('hitl-receipt')).toBeVisible();
    });
  });
});
