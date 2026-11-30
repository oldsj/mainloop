import { expect, test, type Locator, type Page } from '@playwright/test';

/**
 * The main-thread chat in a browser. These are the checks the unit tests cannot make: what the page
 * lays out and where it scrolls.
 *
 * By default the page runs against the fake runner behind the live view (`src/test/msw/e2e-seed.ts`),
 * where every turn is scripted: some streamed text, two Bash calls and a closing answer, streamed a
 * word at a time. With `E2E_BASE_URL` the same specs run against a deployed instance and a real
 * agent (web/README.md, "Browser tests"); the specs that need the seeded requests are skipped then.
 */

const live = !!process.env.E2E_BASE_URL;

/** What the scripted turn says last (ANSWER in the seed). A real agent's reply is whatever it is. */
const ANSWER = 'The workspace holds a README, a server and a web app, and both files read fine.';

/** The message that starts a turn with two tool calls and an answer. */
const ASK = live
  ? (process.env.E2E_PROMPT ??
    'Run `pwd` and then `ls` as two separate shell commands, then answer in one short sentence.')
  : 'list the workspace';

async function open(page: Page, path = '/') {
  await page.goto(path);
  await expect(page.getByTestId('live-session')).toHaveAttribute('data-conn', 'attached');
}

const sendButton = (page: Page) => page.getByRole('button', { name: 'Send', exact: true });

/** Sends `text` and waits for its turn to end: the button reads "Interrupt" while one runs. */
async function ask(page: Page, text = ASK) {
  await page.getByRole('textbox', { name: 'Message' }).fill(text);
  await sendButton(page).click();
  await expect(page.getByRole('button', { name: 'Interrupt' })).toBeVisible();
  await expect(sendButton(page)).toBeVisible({ timeout: live ? 180_000 : 30_000 });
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

test.describe('main thread, live view', () => {
  test("folds a turn's tool calls into one closed line between the question and the answer", async ({
    page
  }) => {
    await open(page);
    await ask(page);
    const log = page.getByTestId('live-log');
    const question = log.getByTestId('live-user').last();
    const answer = log.getByTestId('live-text').last();
    if (!live) await expect(answer).toContainText('both files read fine');

    // One line for the turn's calls, closed: no call or output row is drawn.
    const group = log.getByTestId('live-tools').last();
    const toggle = group.getByTestId('live-tools-toggle');
    await expect(toggle).toHaveText(live ? /\d+ tool calls?/ : /2 tool calls/);
    await expect(toggle).toHaveAttribute('aria-expanded', 'false');
    await expect(log.getByTestId('live-tool')).toHaveCount(0);

    const [q, t, a] = await tops(question, group, answer);
    expect(q).toBeLessThan(t);
    expect(t).toBeLessThan(a);

    // A tap opens the same rows, with their output, and closes them again.
    await toggle.click();
    await expect(toggle).toHaveAttribute('aria-expanded', 'true');
    await expect(log.getByTestId('live-tool').first()).toBeVisible();
    await toggle.click();
    await expect(log.getByTestId('live-tool')).toHaveCount(0);
  });

  test('streams a reply in as it is written, not all at once', async ({ page }) => {
    await open(page);
    // Record every distinct text the newest reply shows, from before the send.
    await page.evaluate(() => {
      const seen: string[] = [];
      Object.assign(window, { __replyTexts: seen });
      const log = document.querySelector('[data-testid="live-log"]')!;
      new MutationObserver(() => {
        const last = [...log.querySelectorAll('[data-testid="live-text"]')].at(-1);
        // The row leads with a bullet that is not part of the reply.
        const text = last?.textContent?.replace(/^●/, '').trim() ?? '';
        if (text && seen.at(-1) !== text) seen.push(text);
      }).observe(log, { subtree: true, childList: true, characterData: true });
    });
    await ask(page);
    const seen = await page.evaluate(
      () => (window as unknown as { __replyTexts: string[] }).__replyTexts
    );
    const final = seen.at(-1)!;
    if (!live) expect(final).toBe(ANSWER);
    // Several states between "nothing" and the whole reply, each longer than the last.
    const partial = seen.filter((text) => text !== final && final.startsWith(text));
    expect(partial.length).toBeGreaterThanOrEqual(live ? 2 : 3);
    const lengths = partial.map((text) => text.length);
    expect(lengths).toEqual([...lengths].sort((x, y) => x - y));
  });

  test('keeps the newest reply in view when a tall request follows the thread', async ({
    page
  }) => {
    // `?hitl=request` puts a pending approval card after the conversation.
    await open(page, live ? '/' : '/?hitl=request');
    const log = page.getByTestId('live-log');
    if (!live) {
      await expect(log.getByRole('button', { name: /approve/i }).first()).toBeVisible();
      // The conversation is long enough to scroll, or this proves nothing.
      expect(await log.evaluate((el) => el.scrollHeight - el.clientHeight)).toBeGreaterThan(200);
    }

    await ask(page);
    const answer = log.getByTestId('live-text').last();
    await expect(answer).toBeVisible();
    // Visible means inside the log's own frame, which is not the window's.
    await expect
      .poll(async () => {
        const [reply, frame] = await Promise.all([answer.boundingBox(), log.boundingBox()]);
        return reply && frame
          ? reply.y >= frame.y - 1 && reply.y + reply.height <= frame.y + frame.height + 1
          : false;
      })
      .toBe(true);
  });

  test.describe('seeded requests', () => {
    test.skip(live, 'needs the fake runner and the seeded requests');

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
      await expect(page.getByTestId('live-user-images').last()).toHaveText(/1 image attached/);
      await expect(page.getByTestId('live-user').last()).toContainText(
        'what is in this screenshot?'
      );
    });

    test('draws an answered approval as one closed line', async ({ page }) => {
      await open(page);
      await page.getByRole('textbox', { name: 'Message' }).fill('perm please');
      await sendButton(page).click();
      const prompt = page.getByTestId('live-perm');
      await expect(prompt).toBeVisible();
      await prompt.getByRole('button', { name: /yes/i }).first().click();
      // The prompt is gone and one line, not a card, says what was decided.
      await expect(prompt).toHaveCount(0);
      const line = page.getByTestId('live-log').getByText(/Bash\(ls \/data\/workspace\) → Yes/);
      await expect(line).toBeVisible();
      expect((await line.boundingBox())!.height).toBeLessThan(40);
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
