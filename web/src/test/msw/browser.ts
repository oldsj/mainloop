import { setupWorker } from 'msw/browser';
import { createChatBackend } from '@/features/chat/handlers';
import { createFakeRunner } from '@/features/live/fakeRunner';
import { createFakeHITL } from '@/features/hitl/handlers';
import { hitlView } from '@/test/fixtures/hitl';
import { baseHandlers } from './handlers';
import { boardSeed, boardSeedRequested } from './board-seed';
import { e2eSeed, e2eSeedRequested } from './e2e-seed';
import { reviewSeed, reviewSeedRequested } from './review-seed';

// The local stack only: a sent message's turn ends after 1.5 s, and `?hitl=request` opens a pending
// approval card. Tests never load this file, so their default chat backend has no turn timer. The
// review seed, when asked for, goes first so its data wins over the empty defaults.
const seed = reviewSeedRequested() ? reviewSeed() : null;
// The Board's fake data, for `?seed=board`: tasks in every column (src/test/msw/board-seed.ts).
const board = boardSeedRequested() ? boardSeed() : null;
// The browser tests' seed (`web/e2e`) brings its own chat backend, runner script and requests.
const e2e = e2eSeedRequested() ? e2eSeed() : null;
const localChat = e2e?.chat ?? createChatBackend({}, { autoEndTurnMs: 1500 });
const localHITL = createFakeHITL(
  e2e?.requests ?? seed?.requests ?? { request: hitlView('request') }
);

export const worker = setupWorker(
  ...(seed?.handlers ?? []),
  ...(board?.handlers ?? []),
  ...(e2e?.handlers ?? []),
  ...baseHandlers,
  // Every session's live channel: open one with `?live=1`. Its input goes to the fake runner for a
  // session whose live view attached, and to the chat backend otherwise.
  ...createFakeRunner({
    step: 400,
    ...e2e?.runner,
    owns: (id, runner) => runner.attaches.some((url) => url.includes(`/sessions/${id}/live`))
  }).handlers,
  ...localChat.handlers,
  ...localHITL.handlers
);
