/**
 * The data behind the browser tests in `web/e2e`: the sidebar's two projects (`sidebar-seed.ts`), and the main thread's live view against the fake
 * runner, with a long conversation already behind it, a pending approval to open with `?hitl=request`
 * and one decided earlier to open with `?hitl=decided`. Load it with `VITE_MSW=1 VITE_MSW_SEED=e2e`,
 * which is what `playwright.config.ts` starts. Tests never load it.
 *
 * The runner is slow on purpose (`STEP_MS` between frames) so a test can see a reply arrive a word
 * at a time, and every turn is scripted: some streamed text, two Bash calls, then the answer.
 */
import { http, HttpResponse } from 'msw';
import { API_URL } from '@/api/config';
import type { components } from '@/api/schema.gen';
import { createChatBackend } from '@/features/chat/handlers';
import { mainThreadFixture, nativeFixture } from '@/features/chat/fixtures';
import type { HITLView } from '@/lib/contract';
import { decisionReceipt, hitlView } from '@/test/fixtures/hitl';
import { sidebarSeed } from './sidebar-seed';

/** True when this load asked for the e2e seed. */
export const e2eSeedRequested = () => import.meta.env.VITE_MSW_SEED === 'e2e';

/** The pause between the fake runner's frames. */
export const STEP_MS = 250;

/** What the scripted turn ends on, streamed a word at a time. */
export const ANSWER =
  'The workspace holds a README, a server and a web app, and both files read fine.';

type Frame = Record<string, unknown>;

/** Fourteen earlier turns, tall enough that the log scrolls on a desktop window and on a phone. */
function history(): Frame[] {
  const frames: Frame[] = [];
  let seq = 0;
  for (let i = 1; i <= 14; i++) {
    frames.push({
      k: 'user',
      seq: ++seq,
      uuid: `old-u${i}`,
      text: `Earlier question ${i}`,
      origin: 'a2a'
    });
    frames.push({
      k: 'sdk',
      seq: ++seq,
      m: {
        type: 'assistant',
        message: {
          id: `old-m${i}`,
          content: [
            {
              type: 'text',
              text: `Earlier answer ${i}. This is the kind of reply that runs over a few lines, so that a transcript of this size does not fit one screen and the log has somewhere to scroll to.`
            }
          ]
        }
      }
    });
    frames.push({
      k: 'sdk',
      seq: ++seq,
      m: { type: 'result', subtype: 'success', is_error: false }
    });
  }
  return frames;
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

/** The stored record the live view is seeded from before it attaches: none, the runner's backlog is the history. */
const emptyTranscript: components['schemas']['SessionTranscript'] = {
  entries: [],
  has_more: false,
  has_earlier: false,
  sources: [],
  live: [],
  live_error: null
};

export function e2eSeed() {
  return {
    handlers: [
      // The sidebar's two projects, for `e2e/sidebar.spec.ts`. The main thread's own session is
      // not among their tasks, so the chat is unaffected.
      ...sidebarSeed().handlers,
      http.get(`${API_URL}/sessions/:id/transcript`, () => HttpResponse.json(emptyTranscript))
    ],
    // The main session runs the SDK runner, so the thread is the live view, as in production.
    chat: createChatBackend({
      mainThread: mainThreadFixture({ native: nativeFixture({ live: true }) })
    }),
    runner: { step: STEP_MS, backlog: history(), extraTools: 1, answer: ANSWER },
    requests: { request: hitlView('request'), decided: decidedRequest() }
  };
}
