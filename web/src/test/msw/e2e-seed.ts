/**
 * The data behind the browser tests in `web/e2e`: the sidebar's two projects (`sidebar-seed.ts`), and
 * the main thread with a long conversation already behind it, a pending approval to open with
 * `?hitl=request` and one decided earlier to open with `?hitl=decided`. Load it with
 * `VITE_MSW=1 VITE_MSW_SEED=e2e`, which is what `playwright.config.ts` starts. Tests never load it.
 *
 * A sent message's turn ends after `TURN_MS`, with `ANSWER` as the reply.
 */
import { createChatBackend } from '@/features/chat/handlers';
import { CONVERSATION_ID, mainThreadFixture, messageFixture } from '@/features/chat/fixtures';
import type { HITLView } from '@/lib/contract';
import { decisionReceipt, hitlView } from '@/test/fixtures/hitl';
import { sidebarSeed } from './sidebar-seed';

/** True when this load asked for the e2e seed. */
export const e2eSeedRequested = () => import.meta.env.VITE_MSW_SEED === 'e2e';

/** How long a sent message's turn runs before the reply lands. */
export const TURN_MS = 2500;

/** What every turn replies. */
export const ANSWER =
  'The workspace holds a README, a server and a web app, and both files read fine.';

/** Fourteen earlier turns, tall enough that the thread scrolls on a desktop window and on a phone. */
function history() {
  const start = Date.now() - 24 * 60 * 60 * 1000;
  const at = (n: number) => new Date(start + n * 60_000).toISOString();
  return Array.from({ length: 14 }, (_, index) => index + 1).flatMap((i) => [
    messageFixture({
      id: `old-u${i}`,
      conversation_id: CONVERSATION_ID,
      role: 'user',
      content: `Earlier question ${i}`,
      created_at: at(2 * i)
    }),
    messageFixture({
      id: `old-m${i}`,
      conversation_id: CONVERSATION_ID,
      role: 'assistant',
      content: `Earlier answer ${i}. This is the kind of reply that runs over a few lines, so that a conversation of this size does not fit one screen and the thread has somewhere to scroll to.`,
      created_at: at(2 * i + 1)
    })
  ]);
}

/** An approval nobody has to act on: answered, and its answer delivered. */
function decidedRequest(): HITLView {
  const pending = hitlView('decided');
  return hitlView('decided', {
    request: { ...pending.request, availability: 'answered' },
    response: decisionReceipt(pending.request),
    transport_state: 'accepted',
    answerable: false,
    requested_at: new Date(Date.now() - 2 * 24 * 60 * 60 * 1000).toISOString(),
    decided_at: new Date(Date.now() - 2 * 24 * 60 * 60 * 1000 + 60_000).toISOString()
  });
}

export function e2eSeed() {
  return {
    // The sidebar's two projects, for `e2e/sidebar.spec.ts`. The main thread's own session is not
    // among their tasks, so the chat is unaffected.
    handlers: sidebarSeed().handlers,
    chat: createChatBackend(
      {
        mainThread: mainThreadFixture({ conversation_id: CONVERSATION_ID }),
        messages: history()
      },
      { autoEndTurnMs: TURN_MS, reply: ANSWER }
    ),
    requests: { request: hitlView('request'), decided: decidedRequest() }
  };
}
