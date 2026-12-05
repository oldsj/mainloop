import {
  memo,
  useCallback,
  useEffect,
  useId,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  type DragEvent,
  type KeyboardEvent,
  type ReactNode
} from 'react';
import { Markdown } from '@/components/markdown/markdown';
import { ControlsHeading, SessionControls } from '@/components/shared/controls-sheet';
import { DeliveredContext } from '@/components/shared/DeliveredContext';
import { CONVERSATION } from '@/components/shared/measure';
import { SessionBar } from '@/components/shared/session-bar';
import { cn } from '@/components/ui/cn';
import { barStatus, type LiveStatus } from '@/lib/barStatus';
import { splitDelivered } from '@/lib/delivered';
import { followTop, isFollowing } from '@/lib/scrollPin';
import {
  EFFORTS,
  MODE_IDS,
  MODE_LABELS,
  type Command,
  type Entry,
  type LiveState,
  type Perm
} from './store';
import { logItems, toolCounts, type ToolGroupEntries } from './turns';
import { ImageThumbnails, useImageAttachments } from '@/features/chat/useImageAttachments';
import type { PendingImage } from '@/features/chat/imageLimits';
import { ComposerFooter } from './ComposerFooter';
import { caretOnFirstLine, caretOnLastLine, sentHistory, step } from './history';
import { liveDeps, useLiveSession, type Conn, type LiveDeps } from './useLiveSession';
import { useQueryClient } from '@tanstack/react-query';
import { keys } from '@/api/keys';
import { answerPair, PAIR_POLL_MS, pairOf, usePendingViews, type PermPair } from './pairing';

const short = (id: string) => (id || '…').replace(/^claude-/, '');

/**
 * A native Claude session driven live through its SDK runner: the transcript as Claude Code prints
 * it, permission prompts, interrupt, model and effort, permission mode, and a composer whose
 * messages queue while a turn runs. Phone first: one column that fills the page.
 *
 * Every turn is an A2A turn, so approvals and questions are the session's requests (the same cards
 * the chat view shows), placed at the end of the transcript. A permission prompt the runner shows
 * live is paired with its request by the permission id and answered through it, as one prompt; until
 * Mainloop has raised the request the prompt shows without choices.
 */
export function LiveSession({
  sessionId,
  stuck,
  onFallback,
  requests,
  pending = [],
  renderBar,
  provider,
  sections,
  notes,
  prefill,
  onPrefillUsed,
  deps
}: {
  sessionId: string;
  /**
   * The task this session belongs to is stuck: no agent is working, whatever the runner last said.
   * The bar says so instead of "working", and the transcript stops showing a turn in flight.
   */
  stuck?: boolean;
  /**
   * Text to put in the composer, unsent: "Ask Mainloop" from the explorer, a task page or the
   * command palette. The composer takes it once and calls `onPrefillUsed`, so the caller clears it.
   */
  prefill?: string;
  onPrefillUsed?: () => void;
  /** Draws the row above the transcript; the main thread passes its header. */
  renderBar?: (bar: LiveBar) => ReactNode;
  /** The session's provider choice, where it has one (the main thread): first in the controls picker. */
  provider?: LiveProvider;
  /** Sections after model and effort in the controls picker, such as web fetch. */
  sections?: (close: () => void) => ReactNode;
  /** Whose choice the model and effort are, shown on the session controls chip. */
  notes?: LiveNotes;
  /** Leaves the live view for the regular one, offered when the live channel is unavailable. */
  onFallback?: () => void;
  /**
   * The session's requests, shown after the transcript, leaving out `skip`: the requests paired with
   * a prompt, and those answered from one, whose answer the prompt already shows.
   */
  requests?: (skip: readonly string[]) => ReactNode;
  /** The ids of the session's pending requests. */
  pending?: readonly string[];
  /** The reads outside the live channel; tests replace them. Keep it stable across renders. */
  deps?: LiveDeps;
}) {
  const live = useLiveSession(sessionId, deps ?? liveDeps);
  const views = usePendingViews(pending);
  const pairs = useMemo(() => {
    const out: Record<string, PermPair> = {};
    for (const p of Object.values(live.state.perms)) {
      const pair = p.chosen == null ? pairOf(views, { id: p.id, toolUseID: p.callId }) : undefined;
      if (pair) out[p.id] = pair;
    }
    return out;
  }, [live.state.perms, views]);
  // A prompt Mainloop has not listed yet: re-read the requests now rather than at the next poll.
  const unpaired = Object.values(live.state.perms)
    .filter((p) => p.chosen == null && !pairs[p.id])
    .map((p) => p.id)
    .join();
  const queryClient = useQueryClient();
  useEffect(() => {
    if (!unpaired) return;
    void queryClient.invalidateQueries({ queryKey: keys.sessionHitl(sessionId) });
    const again = setInterval(
      () => void queryClient.invalidateQueries({ queryKey: keys.sessionHitl(sessionId) }),
      PAIR_POLL_MS
    );
    return () => clearInterval(again);
  }, [unpaired, queryClient, sessionId]);
  // A prompt the live channel settled (answered, denied or aborted by an interrupt): re-read the
  // requests now, so "needs you" clears at once instead of at the next poll.
  const settled = Object.values(live.state.perms)
    .filter((p) => p.chosen != null)
    .map((p) => p.id)
    .join();
  useEffect(() => {
    if (!settled) return;
    void queryClient.invalidateQueries({ queryKey: keys.sessionHitl(sessionId) });
  }, [settled, queryClient, sessionId]);
  const { answer: answerLive } = live;
  const [answeredHere, setAnsweredHere] = useState<readonly string[]>([]);
  const answer = useCallback(
    (permId: string, choice: number) => {
      const pair = pairs[permId];
      if (!pair) return;
      setAnsweredHere((ids) => (ids.includes(pair.requestId) ? ids : [...ids, pair.requestId]));
      answerLive(permId, choice, () => answerPair(pair, choice !== 2, sessionId));
    },
    [pairs, answerLive, sessionId]
  );
  const skip = useMemo(
    () => [...new Set([...Object.values(pairs).map((p) => p.requestId), ...answeredHere])],
    [pairs, answeredHere]
  );
  return (
    <LiveSessionView
      {...live}
      answer={answer}
      paired={pairs}
      onFallback={onFallback}
      requests={requests?.(skip)}
      needsAnswer={pending.length > 0}
      renderBar={renderBar}
      provider={provider}
      sections={sections}
      notes={notes}
      stuck={stuck}
      prefill={prefill}
      onPrefillUsed={onPrefillUsed}
    />
  );
}

export interface LiveSessionViewProps {
  state: LiveState;
  conn: Conn;
  say: (text: string, images?: PendingImage[]) => void;
  interrupt: () => void;
  set: (what: 'model' | 'effort', value: string) => void;
  send: (cmd: Record<string, unknown>) => boolean;
  /** Answers a paired permission prompt: 0 allow, 2 deny. */
  answer: (permId: string, choice: number) => void;
  /** The prompts paired with a session request, by permission id; the rest show without choices. */
  paired?: Readonly<Record<string, unknown>>;
  retry: () => void;
  /** The owner is typing; keeps an attached view from detaching as idle. */
  touch?: () => void;
  onFallback?: () => void;
  requests?: ReactNode;
  needsAnswer?: boolean;
  /** Draws the row above the transcript. Without it the view draws its own. */
  renderBar?: (bar: LiveBar) => ReactNode;
  provider?: LiveProvider;
  /** Sections after model and effort in the controls picker, such as web fetch. */
  sections?: (close: () => void) => ReactNode;
  notes?: LiveNotes;
  /** Text for the composer, taken once; see `LiveSession`. */
  prefill?: string;
  /** See `LiveSession`. */
  stuck?: boolean;
  onPrefillUsed?: () => void;
}

/**
 * Whose choice the model and effort are, in the caller's words (for example "worker default").
 * `all` is one note for the chip when both come from one place; otherwise each part has its own.
 */
export interface LiveNotes {
  all?: string;
  model?: string;
  effort?: string;
  /**
   * What Mainloop has on record for the session, shown until the runner says what it runs: a
   * session that is asleep or has ended reports nothing.
   */
  recorded?: { model?: string; effort?: string };
}

/** The chip's words when neither the runner nor the record names a provider, model or effort. */
const CONTROLS_FALLBACK = 'Model and effort';

/**
 * "Claude · opus-5-5 · high (worker default)": what runs, and whose choice it is. `model` and
 * `effort` are the runner's; where it has not said, the recorded ones stand in, and a part nobody
 * knows is left out, never shown as a placeholder.
 */
export function controlsLabel(
  provider: string | undefined,
  model: string,
  effort: string | undefined,
  notes: LiveNotes = {}
): string {
  const noted = (value: string | undefined, note?: string) =>
    value && note ? `${value} (${note})` : value;
  const shownModel = model || notes.recorded?.model || '';
  const shownEffort = effort || notes.recorded?.effort;
  const label = [
    provider,
    noted(shownModel ? short(shownModel) : '', notes.model),
    noted(shownEffort, notes.effort)
  ]
    .filter(Boolean)
    .join(' · ');
  if (!label) return CONTROLS_FALLBACK;
  // A note for the whole chip is about the model and the effort; with neither, it has no subject.
  return notes.all && (shownModel || shownEffort) ? `${label} (${notes.all})` : label;
}

/** A provider choice for the controls picker: the chip's first word, and the picker's first section. */
export interface LiveProvider {
  label: string;
  section: (close: () => void) => ReactNode;
}

/** What the live view gives the row above it: its status, and any control that goes with it. */
export interface LiveBar {
  status: LiveStatus;
  controls: ReactNode;
}

/**
 * What the channel is doing while it is not attached. A session at rest (asleep, or detached by this
 * view while idle) reads ready, and one being woken for a message reads working: sleep is not the
 * owner's business. The channel's own state stays on the view as `data-conn`, for debugging.
 */
const DETACHED: Record<Exclude<Conn, 'attached'>, LiveStatus> = {
  connecting: 'connecting…',
  reconnecting: 'reconnecting…',
  paused: 'ready',
  asleep: 'ready',
  waking: 'working',
  unavailable: 'unavailable'
};

/**
 * One status for the live view. A request waiting on the owner comes first, attached or not; a
 * detached channel says what it is doing, since the runner's last turn state is stale by then.
 */
export function liveStatus(state: LiveState, conn: Conn, waiting: boolean): LiveStatus {
  if (waiting && state.runner !== 'starting') return 'needs you';
  if (conn !== 'attached') return DETACHED[conn];
  if (state.runner === 'starting') return 'starting';
  if (state.status === 'running') return 'working';
  return 'ready';
}

export function LiveSessionView({
  state,
  conn,
  say,
  interrupt,
  set,
  send,
  answer,
  paired = {},
  retry,
  touch,
  onFallback,
  requests,
  needsAnswer = false,
  renderBar,
  provider,
  sections,
  notes,
  stuck = false,
  prefill,
  onPrefillUsed
}: LiveSessionViewProps) {
  const [sheet, setSheet] = useState(false);
  const busy = state.status !== 'idle';
  const waiting = state.status === 'waiting' || state.deferred || needsAnswer;
  const cycleMode = () => {
    const i = MODE_IDS.indexOf(state.mode as (typeof MODE_IDS)[number]);
    send({ k: 'mode', mode: MODE_IDS[(i + 1) % MODE_IDS.length] });
  };
  // A resting session wakes on the next message without saying so; there is no control for it.
  const bar: LiveBar = {
    status: stuck ? 'stalled' : liveStatus(state, conn, waiting),
    controls: null
  };

  return (
    <section
      aria-label="Live session"
      data-testid="live-session"
      data-conn={conn}
      className="bg-term-bg text-term-fg text-body flex min-h-0 flex-1 flex-col"
    >
      {renderBar ? (
        renderBar(bar)
      ) : (
        <SessionBar
          status={barStatus(null, bar.status)}
          statusTestId="live-status"
          trail={bar.controls}
        />
      )}

      {conn === 'unavailable' ? (
        <div
          role="alert"
          data-testid="live-unavailable"
          className={cn(
            'px-md py-sm border-term-warning mt-sm flex flex-col gap-2 border',
            CONVERSATION
          )}
        >
          <div className="text-term-warning font-semibold">Live view unavailable</div>
          <div className="text-term-fg-muted text-caption">
            The session&apos;s runner is not answering. It may be waking, or its agent may not run
            the SDK runner yet. Still retrying every few seconds.
          </div>
          <div className="flex flex-wrap gap-2">
            <button type="button" onClick={retry} className="border-border px-sm min-h-10 border">
              Retry now
            </button>
            {onFallback ? (
              <button
                type="button"
                onClick={onFallback}
                className="border-border px-sm min-h-10 border"
              >
                Use the chat view
              </button>
            ) : null}
          </div>
        </div>
      ) : null}

      <Log
        state={stuck ? { ...state, activity: null } : state}
        answer={answer}
        paired={paired}
        requests={requests}
      />

      <Composer
        state={state}
        busy={busy}
        say={say}
        set={set}
        touch={touch}
        interrupt={interrupt}
        cycleMode={cycleMode}
        provider={provider}
        sections={sections}
        notes={notes}
        prefill={prefill}
        onPrefillUsed={onPrefillUsed}
        controlsOpen={sheet}
        setControlsOpen={setSheet}
      />
    </section>
  );
}

function Log({
  state,
  answer,
  paired,
  requests
}: {
  state: LiveState;
  answer: LiveSessionViewProps['answer'];
  paired: Readonly<Record<string, unknown>>;
  requests?: ReactNode;
}) {
  const ref = useRef<HTMLDivElement>(null);
  const transcript = useRef<HTMLDivElement>(null);
  const stick = useRef(true);
  const hasRequests = !!requests;
  // Request cards after the transcript must not push the newest line out of view: the log rests on
  // the transcript's end, not the cards'.
  const rest = () => (hasRequests ? transcript.current : null);
  useLayoutEffect(() => {
    const el = ref.current;
    if (el && stick.current) el.scrollTop = followTop(el, rest());
  });
  return (
    <div
      ref={ref}
      data-testid="live-log"
      aria-live="polite"
      onScroll={(e) => {
        stick.current = isFollowing(e.currentTarget, rest(), 60);
      }}
      className="px-md py-sm min-h-0 flex-1 overflow-y-auto overscroll-contain"
    >
      {/* The scroller is the full width; the transcript inside it stops at the terminal width. */}
      <div className={cn('gap-sm flex flex-col', CONVERSATION)}>
        <div ref={transcript} className="gap-sm flex flex-col">
          {logItems(state.entries).map((item) =>
            item.t === 'tools' ? (
              <ToolGroup key={`tools-${item.id}`} entries={item.entries} />
            ) : (
              <Row
                key={item.entry.id}
                entry={item.entry}
                perm={item.entry.t === 'perm' ? state.perms[item.entry.permId] : undefined}
                answerable={item.entry.t === 'perm' && Object.hasOwn(paired, item.entry.permId)}
                answer={answer}
              />
            )
          )}
          {state.activity ? (
            <div className="text-term-warning">
              ✻ {state.activity}…{' '}
              <span className="text-term-fg-muted text-caption">esc to interrupt</span>
            </div>
          ) : null}
        </div>
        {requests ? <div>{requests}</div> : null}
      </div>
    </div>
  );
}

/** A report's line that names what the owner must do. A message carrying one is never cut. */
const OWNER_ACTION = /^Owner action needed:/m;

/**
 * A message from the owner or from Mainloop on their behalf. A long one, such as a task report
 * forwarded to this session, shows its first lines with "Show all", so one message cannot fill the
 * transcript. It is cut by the lines actually drawn, so a phone and a wide window each get it right.
 */
function UserRow({
  text: delivered,
  queued,
  joins,
  images
}: {
  text: string;
  queued?: boolean;
  joins?: boolean;
  /** How many images went with the message. */
  images?: number;
}) {
  // What Mainloop put in front of the message folds away, so the row leads with what was written.
  const { context, message: text } = useMemo(() => splitDelivered(delivered), [delivered]);
  const box = useRef<HTMLDivElement>(null);
  const [expanded, setExpanded] = useState(false);
  // Whether the clamped text is cut. Measured while clamped and kept while expanded, so the button
  // that opened it stays to close it.
  const [cut, setCut] = useState(false);
  const clamps = !OWNER_ACTION.test(text);
  useLayoutEffect(() => {
    const el = box.current;
    if (!el || !clamps || expanded) return;
    const measure = () => setCut(el.scrollHeight > el.clientHeight + 1);
    measure();
    if (typeof ResizeObserver === 'undefined') return;
    const observer = new ResizeObserver(measure);
    observer.observe(el);
    return () => observer.disconnect();
  }, [text, clamps, expanded]);
  return (
    <div
      data-testid="live-user"
      className={cn('bg-term-bg-secondary px-sm py-xs', queued && 'opacity-60')}
    >
      {context ? <DeliveredContext text={context} /> : null}
      <div
        ref={box}
        className={cn(
          '[overflow-wrap:anywhere] whitespace-pre-wrap',
          // Ten lines, then "Show all". The class is literal so Tailwind generates it.
          clamps && !expanded && 'line-clamp-10'
        )}
      >
        <span className="text-term-accent">❯ </span>
        {text}
        {queued ? (
          <span className="text-term-fg-muted text-caption">
            {joins ? ' queued · joins this turn' : ' queued · sends when this turn ends'}
          </span>
        ) : null}
      </div>
      {images ? (
        <div className="text-term-fg-muted text-caption pl-[2ch]" data-testid="live-user-images">
          ⎿ {images === 1 ? '1 image' : `${images} images`} attached
        </div>
      ) : null}
      {clamps && cut ? (
        <button
          type="button"
          aria-expanded={expanded}
          onClick={() => setExpanded((open) => !open)}
          className="text-term-fg-muted hover:text-term-fg min-h-control text-caption underline"
          data-testid="live-user-toggle"
        >
          {expanded ? 'Show less' : 'Show all'}
        </button>
      ) : null}
    </div>
  );
}

const Row = memo(function Row({
  entry: e,
  perm,
  answerable,
  answer
}: {
  entry: Entry;
  perm?: Perm;
  answerable: boolean;
  answer: LiveSessionViewProps['answer'];
}) {
  switch (e.t) {
    case 'user':
      return <UserRow text={e.text} queued={e.queued} joins={e.joins} images={e.images} />;
    case 'text':
      return (
        <div data-testid="live-text" className="flex min-w-0">
          <span className="w-[2ch] flex-none" aria-hidden="true">
            ●
          </span>
          <Markdown className="flex-1">{e.text}</Markdown>
        </div>
      );
    case 'sys':
      return <div className="text-term-fg-muted text-caption pl-[2ch]">{e.text}</div>;
    case 'interrupted':
      return <div className="text-term-fg-muted text-caption pl-[2ch]">⎿ Interrupted</div>;
    case 'tool':
      return <ToolRow entry={e} />;
    case 'diff':
      return (
        <div className="border-border text-caption overflow-x-auto border">
          <div className="text-term-fg-muted px-sm py-xs border-border-subtle border-b">
            {e.verb} {e.file} · +{e.lines.filter((l) => l[0] === '+').length} −
            {e.lines.filter((l) => l[0] === '-').length}
          </div>
          <pre className="py-xs m-0 font-mono">
            {e.lines.map((l, i) => (
              <span
                key={i}
                className={cn('px-sm block', l[0] === '+' ? 'text-term-green' : 'text-term-error')}
              >
                {l[0]} {l[1]}
              </span>
            ))}
          </pre>
        </div>
      );
    case 'perm':
      return perm ? <PermCard perm={perm} answerable={answerable} answer={answer} /> : null;
  }
});

/**
 * A turn's tool calls as one quiet line, closed. The calls and their output are the same rows as
 * before, one tap further in, so the answer sits right under the question. Only a failed count is
 * drawn in the error colour; the group stays closed.
 */
function ToolGroup({ entries }: { entries: ToolGroupEntries }) {
  const [open, setOpen] = useState(false);
  const { calls, failed, running } = toolCounts(entries);
  const body = useId();
  return (
    <div data-testid="live-tools" className="min-w-0">
      <button
        type="button"
        aria-expanded={open}
        aria-controls={body}
        onClick={() => setOpen(!open)}
        data-testid="live-tools-toggle"
        className="text-term-fg-muted min-h-control text-caption flex w-full min-w-0 gap-[1ch] text-left"
      >
        <span aria-hidden="true" className="flex-none">
          {open ? '▾' : '▸'}
        </span>
        <span className="min-w-0 truncate">
          {calls} tool {calls === 1 ? 'call' : 'calls'}
          {failed > 0 ? (
            <span className="text-term-error" data-testid="live-tools-failed">
              {' · '}
              {failed} failed
            </span>
          ) : null}
          {running > 0 ? ' · running' : null}
        </span>
      </button>
      {open ? (
        <div id={body} className="gap-xs flex flex-col pl-[2ch]">
          {entries.map((e) =>
            e.t === 'tool' ? (
              <ToolRow key={e.id} entry={e} />
            ) : (
              <Row key={e.id} entry={e} answerable={false} answer={noAnswer} />
            )
          )}
        </div>
      ) : null}
    </div>
  );
}

const noAnswer: LiveSessionViewProps['answer'] = () => {};

function ToolRow({ entry: e }: { entry: Extract<Entry, { t: 'tool' }> }) {
  const [open, setOpen] = useState(false);
  const hasOut = e.out.length > 0 && e.status !== 'run';
  return (
    <button
      type="button"
      data-testid="live-tool"
      aria-expanded={open}
      onClick={() => setOpen(!open)}
      className="block w-full min-w-0 text-left"
    >
      <span className="flex min-w-0 gap-[1ch]">
        <span
          aria-hidden="true"
          className={cn(
            'flex-none',
            e.status === 'run' && 'text-term-accent animate-pulse',
            e.status === 'ok' && 'text-term-green',
            e.status === 'err' && 'text-term-error'
          )}
        >
          ●
        </span>
        <span className="flex-none font-semibold">{e.name}</span>
        <span
          className={cn(
            'text-term-fg-muted min-w-0',
            open ? '[overflow-wrap:anywhere] whitespace-pre-wrap' : 'truncate'
          )}
        >
          {e.arg}
        </span>
      </span>
      {hasOut && open ? (
        <span
          data-testid="live-tool-out"
          className={cn(
            'text-term-fg-muted text-caption block pl-[3ch] [overflow-wrap:anywhere] whitespace-pre-wrap',
            e.status === 'err' && 'text-term-error'
          )}
        >
          <span className="-ml-[2ch]">⎿ </span>
          {e.out.join('\n')}
        </span>
      ) : null}
      {hasOut && !open ? (
        // Closed, the result is one line however long its first line is (a JSON result has no line
        // breaks at all), so one tool call cannot fill the transcript. The count stays in view.
        <span
          data-testid="live-tool-out"
          className={cn(
            'text-term-fg-muted text-caption flex min-w-0 pl-[1ch] whitespace-pre',
            e.status === 'err' && 'text-term-error'
          )}
        >
          <span className="flex-none">⎿ </span>
          <span className="min-w-0 truncate">{e.out[0]}</span>
          {e.out.length > 1 ? (
            <span className="flex-none">{`  … +${e.out.length - 1} lines`}</span>
          ) : null}
        </span>
      ) : null}
    </button>
  );
}

function PermCard({
  perm,
  answerable,
  answer
}: {
  perm: Perm;
  answerable: boolean;
  answer: LiveSessionViewProps['answer'];
}) {
  // A session request takes approve or reject, so there is no "don't ask again" here.
  const opts = ['Yes', 'No'];
  if (perm.chosen != null) {
    const denied = perm.chosen === 2 || perm.chosen === -1;
    const label = perm.chosen === -1 ? 'cancelled' : denied ? 'No' : 'Yes';
    return (
      <div className="text-term-fg-muted text-caption [overflow-wrap:anywhere]">
        {perm.tool}({perm.arg.length > 48 ? perm.arg.slice(0, 48) + '…' : perm.arg}) →{' '}
        <span className={denied ? 'text-term-error' : 'text-term-green'}>{label}</span>
      </div>
    );
  }
  return (
    <div
      role="group"
      aria-label={perm.title}
      data-testid="live-perm"
      className="border-term-warning px-sm py-xs flex flex-col gap-1 border"
    >
      <div className="text-term-warning font-semibold">{perm.title}</div>
      <div className="pl-[2ch] [overflow-wrap:anywhere] whitespace-pre-wrap">{perm.arg}</div>
      {perm.why ? <div className="text-term-fg-muted text-caption pl-[2ch]">{perm.why}</div> : null}
      <div className="mt-1">Do you want to proceed?</div>
      {answerable ? (
        opts.map((o, k) => (
          <button
            key={o}
            type="button"
            onClick={() => answer(perm.id, k === 0 ? 0 : 2)}
            className="hover:bg-term-bg-secondary min-h-10 pl-[2ch] text-left"
          >
            {k + 1}. {o}
          </button>
        ))
      ) : (
        <div className="text-term-fg-muted text-caption pl-[2ch]" role="status">
          Waiting for Mainloop to record the request…
        </div>
      )}
    </div>
  );
}

function Composer({
  state,
  busy,
  say,
  set,
  touch,
  interrupt,
  cycleMode,
  provider,
  sections,
  notes,
  prefill,
  onPrefillUsed,
  controlsOpen,
  setControlsOpen
}: {
  state: LiveState;
  prefill?: string;
  onPrefillUsed?: () => void;
  busy: boolean;
  say: LiveSessionViewProps['say'];
  set: LiveSessionViewProps['set'];
  touch?: () => void;
  interrupt: () => void;
  cycleMode: () => void;
  provider?: LiveProvider;
  /** Sections after model and effort in the controls picker, such as web fetch. */
  sections?: (close: () => void) => ReactNode;
  notes?: LiveNotes;
  /** The controls picker, opened from the chip below the input and by `/model` or `/effort`. */
  controlsOpen: boolean;
  setControlsOpen: (open: boolean) => void;
}) {
  const [text, setText] = useState('');
  const [sel, setSel] = useState(0);
  const ta = useRef<HTMLTextAreaElement>(null);
  // A screenshot pasted (Cmd+V) or an image dropped on the box goes with the next message.
  const attached = useImageAttachments(true);
  // History: `at` is the recalled message, null while editing the draft; the draft is kept aside
  // while recalling and comes back when Down steps past the newest message.
  const history = useMemo(() => sentHistory(state.entries), [state.entries]);
  const [at, setAt] = useState<number | null>(null);
  const [historyOpen, setHistoryOpen] = useState(false);
  const draft = useRef('');
  const caretToEnd = useRef(false);
  const matches: Command[] = /^\/\S*$/.test(text)
    ? [
        ...state.commands.filter((c) => c.name.startsWith(text)),
        ...state.commands.filter((c) => !c.name.startsWith(text) && c.name.includes(text.slice(1)))
      ]
    : [];
  const picked = matches[Math.min(sel, matches.length - 1)];
  const open =
    at === null && picked !== undefined && !(matches.length === 1 && picked.name === text);

  useEffect(() => {
    const el = ta.current;
    if (!el) return;
    el.style.height = 'auto';
    el.style.height = Math.min(el.scrollHeight, 150) + 'px';
    if (caretToEnd.current) {
      caretToEnd.current = false;
      el.setSelectionRange(el.value.length, el.value.length);
    }
  }, [text]);

  // A prefill goes ahead of whatever is being typed, once, and the caret moves to its end so the
  // owner can type on. A draft that already starts with it (the same button pressed twice) is left.
  const appliedPrefill = useRef<string | undefined>(undefined);
  useEffect(() => {
    if (!prefill) appliedPrefill.current = undefined;
    if (!prefill || prefill === appliedPrefill.current) return;
    appliedPrefill.current = prefill;
    setAt(null);
    setText((existing) =>
      existing.startsWith(prefill) ? existing : existing.trim() ? prefill + existing : prefill
    );
    caretToEnd.current = true;
    ta.current?.focus();
    onPrefillUsed?.();
  }, [prefill, onPrefillUsed]);

  const recall = (to: number | null) => {
    if (at === null) draft.current = text;
    setAt(to);
    setText(to === null ? draft.current : (history[to] ?? ''));
    setSel(0);
    caretToEnd.current = true;
  };

  const submit = (value = text) => {
    const t = value.trim();
    const images = attached.images;
    if (!t && images.length === 0) return;
    setText('');
    setSel(0);
    setAt(null);
    setHistoryOpen(false);
    draft.current = '';
    // /model and /effort are Claude Code's own commands, not messages: with no argument they open
    // the picker, with one they set the session's next turns. Neither reaches Claude.
    const local = images.length === 0 ? /^\/(model|effort)(?:\s+(\S+))?$/.exec(t) : null;
    if (local) {
      if (local[2]) set(local[1] as 'model' | 'effort', local[2]);
      else setControlsOpen(true);
      return;
    }
    attached.clear();
    say(t, images.length > 0 ? images : undefined);
  };

  const dropImages = (e: DragEvent<HTMLDivElement>) => {
    const dropped = Array.from(e.dataTransfer.files).filter((f) => f.type.startsWith('image/'));
    if (dropped.length === 0) return;
    e.preventDefault();
    void attached.add(dropped);
  };

  const onKey = (e: KeyboardEvent<HTMLTextAreaElement>) => {
    if (open && (e.key === 'ArrowDown' || e.key === 'ArrowUp')) {
      e.preventDefault();
      setSel((s) => (s + (e.key === 'ArrowDown' ? 1 : -1) + matches.length) % matches.length);
      return;
    }
    // Up on the first line and Down on the last step through sent messages; elsewhere the caret moves.
    if ((e.key === 'ArrowUp' || e.key === 'ArrowDown') && !e.shiftKey && !e.altKey) {
      const el = e.currentTarget;
      const up = e.key === 'ArrowUp';
      const edge = up
        ? caretOnFirstLine(el.value, el.selectionStart, el.selectionEnd)
        : caretOnLastLine(el.value, el.selectionStart, el.selectionEnd);
      const to = edge ? step(at, history.length, up ? 'up' : 'down') : undefined;
      if (to !== undefined) {
        e.preventDefault();
        recall(to);
      }
      return;
    }
    if (open && e.key === 'Tab' && !e.shiftKey) {
      e.preventDefault();
      setText(picked.name + ' ');
      return;
    }
    if (e.key === 'Tab' && e.shiftKey) {
      e.preventDefault();
      cycleMode();
      return;
    }
    if (e.key === 'Enter' && !e.shiftKey) {
      e.preventDefault();
      submit(open ? picked.name : text);
      return;
    }
    if (e.key === 'Escape') {
      if (historyOpen) setHistoryOpen(false);
      else if (open) setText('');
      else interrupt();
    }
  };

  const stop = busy && !text.trim() && attached.images.length === 0;
  return (
    <div className="px-md py-sm border-border-subtle border-t">
      {/* As wide as the transcript; the menus above the box open against it. */}
      <div className={cn('relative flex flex-col gap-1', CONVERSATION)}>
        {historyOpen && history.length ? (
          <div
            role="listbox"
            aria-label="Sent messages"
            className="bg-term-bg-secondary border-term-border absolute right-0 bottom-full left-0 flex max-h-[46vh] flex-col overflow-y-auto border"
          >
            {history.slice(-10).map((h, k, recent) => {
              const index = history.length - recent.length + k;
              return (
                <button
                  key={index}
                  type="button"
                  role="option"
                  aria-selected={index === at}
                  onClick={() => {
                    recall(index);
                    setHistoryOpen(false);
                    ta.current?.focus();
                  }}
                  className={cn(
                    'px-sm min-h-10 truncate py-2 text-left',
                    index === at && 'bg-term-selection'
                  )}
                >
                  {h}
                </button>
              );
            })}
          </div>
        ) : null}
        {open ? (
          <div
            role="listbox"
            aria-label="Commands"
            className="bg-term-bg-secondary border-term-border absolute right-0 bottom-full left-0 flex max-h-[46vh] flex-col overflow-y-auto border"
          >
            {matches.slice(0, 80).map((c, k) => (
              <button
                key={c.name}
                type="button"
                role="option"
                aria-selected={k === sel}
                onClick={() => {
                  setText(c.name + ' ');
                  ta.current?.focus();
                }}
                className={cn(
                  'px-sm py-xs gap-sm grid grid-cols-[auto_1fr] items-baseline text-left',
                  k === sel && 'bg-term-selection'
                )}
              >
                <span>{c.name}</span>
                <span className="text-term-fg-muted text-caption truncate">{c.description}</span>
              </button>
            ))}
          </div>
        ) : null}
        <ImageThumbnails
          images={attached.images}
          onRemove={attached.remove}
          className="gap-xs pt-sm flex flex-wrap"
        />
        {attached.error ? (
          <p
            className="text-term-error text-caption"
            role="alert"
            data-testid="composer-image-error"
          >
            {attached.error}
          </p>
        ) : null}
        <div
          className="border-border focus-within:border-ring pl-sm flex items-end gap-2 border p-1"
          onDrop={dropImages}
          onDragOver={(e) => e.preventDefault()}
        >
          <span className="text-term-accent pb-1" aria-hidden="true">
            ❯
          </span>
          <textarea
            ref={ta}
            rows={1}
            value={text}
            onChange={(e) => {
              setText(e.target.value);
              setSel(0);
              touch?.();
            }}
            onKeyDown={onKey}
            onPaste={attached.paste}
            placeholder={
              state.deferred
                ? 'Answer the request first'
                : busy
                  ? 'Queue a message'
                  : 'Message, or / for commands'
            }
            aria-label="Message"
            className="placeholder:text-term-fg-muted text-field max-h-[9em] min-w-0 flex-1 resize-none bg-transparent py-1 leading-snug outline-none"
          />
          <button
            type="button"
            onClick={() => (stop ? interrupt() : submit())}
            aria-label={stop ? 'Interrupt' : 'Send'}
            className={cn(
              'size-control min-h-9 min-w-9 flex-none',
              stop ? 'text-term-error' : 'text-term-fg-muted hover:text-term-fg'
            )}
          >
            {stop ? '■' : '↵'}
          </button>
        </div>
        <ComposerFooter
          controls={
            <>
              <SessionControls
                label={controlsLabel(provider?.label, state.model, state.effort, notes)}
                title="Session controls"
                open={controlsOpen}
                onOpenChange={setControlsOpen}
                data-testid="session-controls"
              >
                <ControlsPicker
                  state={state}
                  set={set}
                  provider={provider}
                  sections={sections}
                  close={() => setControlsOpen(false)}
                />
              </SessionControls>
              <button
                type="button"
                onClick={cycleMode}
                className={cn('min-h-8 flex-none', state.mode !== 'default' && 'text-term-magenta')}
              >
                ⏵⏵ {MODE_LABELS[state.mode] ?? state.mode}
              </button>
            </>
          }
          cwd={state.cwd}
          history={
            history.length ? (
              <button
                type="button"
                aria-label="Sent messages"
                aria-expanded={historyOpen}
                onClick={() => setHistoryOpen(!historyOpen)}
                className={cn('px-xs min-h-8 flex-none', historyOpen && 'text-term-fg')}
              >
                ↑ history
              </button>
            ) : null
          }
        />
      </div>
    </div>
  );
}

/** The picker's sections: the provider where the session has one, then model and effort, then the rest. */
function ControlsPicker({
  state,
  set,
  provider,
  sections,
  close
}: {
  state: LiveState;
  set: LiveSessionViewProps['set'];
  provider?: LiveProvider;
  /** Sections after model and effort in the controls picker, such as web fetch. */
  sections?: (close: () => void) => ReactNode;
  close: () => void;
}) {
  const cur = state.models.find((m) => m.value === state.model);
  const efforts = cur?.supportedEffortLevels?.length ? cur.supportedEffortLevels : EFFORTS;
  return (
    <>
      {provider ? provider.section(close) : null}
      <ControlsHeading>Model</ControlsHeading>
      <div role="radiogroup" aria-label="Models" className="flex flex-col gap-1">
        {state.models.length ? (
          state.models.map((m) => (
            <button
              key={m.value}
              type="button"
              role="radio"
              aria-checked={m === cur}
              onClick={() => {
                set('model', m.value);
                close();
              }}
              className={cn(
                'border-border-subtle px-sm hover:bg-accent grid grid-cols-[1.5ch_1fr_auto] items-baseline gap-2 border py-2 text-left',
                m === cur && 'border-term-fg bg-term-selection'
              )}
            >
              <span>{m === cur ? '❯' : ''}</span>
              <span>{m.displayName || m.value}</span>
              <span className="text-term-fg-muted text-caption">{m.value}</span>
              {m.description ? (
                <span className="text-term-fg-muted text-caption col-span-2 col-start-2">
                  {m.description}
                </span>
              ) : null}
            </button>
          ))
        ) : (
          <p className="text-term-fg-muted text-caption">No model list yet.</p>
        )}
      </div>
      <ControlsHeading>Effort</ControlsHeading>
      <div
        role="radiogroup"
        aria-label="Effort"
        className="border-border-subtle grid border"
        style={{ gridTemplateColumns: `repeat(${efforts.length}, 1fr)` }}
      >
        {efforts.map((x) => (
          <button
            key={x}
            type="button"
            role="radio"
            aria-checked={state.effort === x}
            onClick={() => {
              set('effort', x);
              close();
            }}
            className={cn(
              'border-border-subtle hover:bg-accent min-h-control text-caption border-l first:border-l-0',
              state.effort === x && 'bg-term-selection'
            )}
          >
            {x}
          </button>
        ))}
      </div>
      {sections ? sections(close) : null}
      <button
        type="button"
        onClick={close}
        className="border-border-subtle hover:bg-accent min-h-control border md:hidden"
      >
        Close
      </button>
    </>
  );
}
