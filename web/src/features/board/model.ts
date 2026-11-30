/**
 * The Board's rules: which column a task sits in and what its card says. Pure, so every rule tests
 * without a QueryClient. Everything is derived from the reads the shell already keeps fresh (the
 * task list, `/attention` and the projects); nothing here stores state, and a column is never
 * something the owner sets (docs/specs/board.md).
 */
import { heldUntilText, briefSnippet, prStage, shortProject } from '@/features/explorer/model';
import { isHeld, isIdle, statusLine, workGroup } from '@/features/home/model';
import {
  problemItems,
  taskIdOf,
  attentionKey,
  ageLabel,
  type AttentionItem
} from '@/features/inbox/model';
import { ownerWork } from '@/features/inbox/ownerWork';
import type { ProjectRow } from '@/features/projects/model';
import type { TaskView } from '@/lib/contract';
import { statusTone, type Tone } from '@/lib/taskState';
import { httpsUrl } from '@/lib/url';

export type ColumnId = 'needs' | 'working' | 'waiting' | 'done';

export const COLUMNS: readonly { id: ColumnId; label: string }[] = [
  { id: 'needs', label: 'Needs you' },
  { id: 'working', label: 'Working' },
  { id: 'waiting', label: 'Waiting' },
  { id: 'done', label: 'Done' }
];

/** Finished work stays in Done for a day; older work is behind "Show older". */
export const DONE_WINDOW_MS = 24 * 60 * 60 * 1000;
/** How many older finished tasks "Show older" brings in, newest first. */
export const OLDER_LIMIT = 50;

/** What a card opens: a task's page, or the Inbox row of an owner action that names no task. */
export type CardTarget = { kind: 'task'; id: string } | { kind: 'inbox'; item: string };

export interface BoardCard {
  /** Unique on the board. */
  id: string;
  column: ColumnId;
  title: string;
  projectId: string | null;
  /** The repository without its owner, or null for a task that belongs to no project. */
  project: string | null;
  /** A project's standing supervisor or a coordinating task, as opposed to a worker. */
  supervisor: boolean;
  /** A standing supervisor at rest: shown only when the filter asks for it. */
  idle: boolean;
  tone: Tone;
  /** When the task last changed, as an ISO time. */
  at: string;
  /** The one line of latest status. */
  line: string;
  /** Needs you: why, in the server's words. */
  reason?: string;
  /** Needs you: the action the agent recommends, when it named one. */
  action?: string;
  /** Needs you: how many more owner actions the same task has. */
  more: number;
  pr: { number: number | null; url: string | null } | null;
  target: CardTarget;
  /** Done: finished more than `DONE_WINDOW_MS` ago. */
  older: boolean;
}

export interface BoardSource {
  tasks: TaskView[];
  attention: AttentionItem[];
  projects: ProjectRow[];
}

/** Reasons a waiting task is waiting on something other than the owner or an agent's own turn. */
const WAITING_REASONS = new Set(['ci', 'publication', 'awaiting_child']);

const time = (iso: string) => Date.parse(iso);

function titleOf(view: TaskView): string {
  const title = view.task.title.trim();
  return title || briefSnippet(view.task.brief, 60) || 'Untitled task';
}

function prOf(view: TaskView): BoardCard['pr'] {
  const { pr_number, pr_url } = view.projection;
  const url = httpsUrl(pr_url);
  return pr_number != null || url ? { number: pr_number ?? null, url } : null;
}

const prLabel = (view: TaskView) =>
  view.projection.pr_number != null ? `PR #${view.projection.pr_number}` : 'PR';

/** What the agent last said it needs from the owner: the open decision, else its latest report's ask. */
function recommendedAction(view: TaskView): string | undefined {
  const asked =
    view.task.owner_decision?.action?.trim() || view.reports.at(-1)?.owner_action?.trim();
  return asked ? briefSnippet(asked, 160) : undefined;
}

/** A task's own latest report, flattened to one line. */
function reportLine(view: TaskView): string | undefined {
  const report = view.reports.at(-1);
  return report ? briefSnippet(report.summary, 140) : undefined;
}

/** The words for a task that needs the owner but that `/attention` does not list. */
function needsReason(view: TaskView): string {
  if (view.task.status === 'failed') return 'Failed: retry, reassign or cancel';
  if (view.task.reason === 'publication' && prStage(view) === 'review') {
    return `${prLabel(view)} is green and waits for you to merge`;
  }
  return statusLine(view);
}

/** The line for a task that waits on CI, a review, a merge, a child or a hold. */
function waitingLine(view: TaskView, now: number): string {
  if (isHeld(view, now)) {
    const until = heldUntilText(view.task.held_until ?? '', now);
    const why = view.task.held_reason?.trim();
    return why ? `Set aside ${until} · ${briefSnippet(why, 80)}` : `Set aside ${until}`;
  }
  const stage = prStage(view);
  if (stage === 'review') return `${prLabel(view)} · CI passing, waiting for review`;
  if (stage === 'landing') {
    return view.projection.pr_state === 'merged'
      ? `${prLabel(view)} · merged, settling`
      : `${prLabel(view)} · merging`;
  }
  return statusLine(view);
}

function baseCard(
  view: TaskView,
  projects: ProjectRow[],
  column: ColumnId,
  now: number
): BoardCard {
  const { task } = view;
  const project = projects.find((row) => row.id === task.project_id);
  const age = now - time(task.updated_at);
  return {
    id: `task:${task.id}`,
    column,
    title: titleOf(view),
    projectId: task.project_id,
    project: project ? shortProject(project.full_name) : null,
    supervisor: task.standing || task.mode === 'coordination',
    idle: false,
    tone: statusTone(task.status),
    at: task.updated_at,
    line: statusLine(view),
    more: 0,
    pr: prOf(view),
    target: { kind: 'task', id: task.id },
    older: column === 'done' && age > DONE_WINDOW_MS
  };
}

/**
 * Every card on the board, newest change first within each column.
 *
 * - **Needs you**: a task `/attention` lists as an owner action (one card, however many actions it
 *   has), a task that needs a decision `/attention` does not list (a failure that can be retried, a
 *   pull request waiting to be merged), and an owner action that names no task.
 * - **Waiting**: waiting on CI, publication or a child; a pull request open and green or being merged;
 *   a task the main thread set aside; a task Mainloop is recovering.
 * - **Working**: queued, running, or any other waiting state with the agent's own turn to come.
 * - **Done**: completed or cancelled; `older` marks those past the window.
 *
 * A failed task nobody can act on, and a failure older than a week, are on no column: they are
 * found on their project's page, as elsewhere.
 */
export function buildBoard(source: BoardSource, now: number = Date.now()): BoardCard[] {
  const { tasks, attention, projects } = source;
  const byId = new Map(tasks.map((view) => [view.task.id, view]));
  const work = ownerWork(attention, tasks, now);

  const cards: BoardCard[] = [];
  const placed = new Set<string>();

  // Needs you, from the owner actions the server lists.
  const actionsByTask = new Map<string, AttentionItem[]>();
  const orphans: AttentionItem[] = [];
  for (const item of work.needs) {
    const taskId = taskIdOf(item.task_id, item.href);
    if (taskId && byId.has(taskId)) {
      actionsByTask.set(taskId, [...(actionsByTask.get(taskId) ?? []), item]);
    } else {
      orphans.push(item);
    }
  }
  for (const [taskId, items] of actionsByTask) {
    const view = byId.get(taskId)!;
    const card = baseCard(view, projects, 'needs', now);
    card.tone = 'attention';
    card.reason = briefSnippet(items[0]!.needed || items[0]!.title, 140);
    card.action = recommendedAction(view);
    card.more = items.length - 1;
    card.line = reportLine(view) ?? statusLine(view);
    cards.push(card);
    placed.add(taskId);
  }
  for (const view of work.needsTasks) {
    const card = baseCard(view, projects, 'needs', now);
    card.tone = 'attention';
    card.reason = needsReason(view);
    card.action = recommendedAction(view);
    card.line = reportLine(view) ?? statusLine(view);
    cards.push(card);
    placed.add(view.task.id);
  }
  for (const item of orphans) {
    cards.push({
      id: `item:${attentionKey(item)}`,
      column: 'needs',
      title: item.title,
      projectId: null,
      project: null,
      supervisor: false,
      idle: false,
      tone: 'attention',
      at: item.queue_item?.created_at ?? '',
      line: item.kind === 'review' ? 'Proposal to review' : 'Waiting for your answer',
      reason: briefSnippet(item.needed || item.title, 140),
      more: 0,
      pr: null,
      target: { kind: 'inbox', item: attentionKey(item) },
      older: false
    });
  }

  // Mainloop's own recovery work, by task.
  const recovering = new Map<string, string>();
  for (const item of problemItems(attention)) {
    const taskId = taskIdOf(item.task_id, item.href);
    if (taskId && !recovering.has(taskId)) recovering.set(taskId, item.needed || item.title);
  }

  for (const view of tasks) {
    if (placed.has(view.task.id)) continue;
    const { status } = view.task;
    if (status === 'completed' || status === 'cancelled') {
      const card = baseCard(view, projects, 'done', now);
      card.tone = status === 'completed' ? 'ok' : 'muted';
      card.line = reportLine(view) ?? statusLine(view);
      cards.push(card);
      continue;
    }
    if (isIdle(view)) {
      const card = baseCard(view, projects, 'waiting', now);
      card.tone = 'muted';
      card.idle = true;
      card.line = 'Idle, waiting for its next message';
      cards.push(card);
      continue;
    }
    const group = workGroup(view, null, now);
    // A failed task nobody can act on, or one past the week: on no column.
    if (status === 'failed' || group === null) continue;
    const recovery = recovering.get(view.task.id);
    const waiting =
      isHeld(view, now) ||
      group === 'problem' ||
      recovery !== undefined ||
      prStage(view) !== null ||
      (status === 'waiting' && view.task.reason != null && WAITING_REASONS.has(view.task.reason));
    const card = baseCard(view, projects, waiting ? 'waiting' : 'working', now);
    if (waiting) {
      card.tone = recovery !== undefined || group === 'problem' ? 'muted' : 'active';
      card.line =
        recovery !== undefined
          ? `Mainloop is recovering: ${briefSnippet(recovery, 100)}`
          : group === 'problem'
            ? statusLine(view)
            : waitingLine(view, now);
    } else {
      card.tone = 'active';
      card.line = reportLine(view) ?? statusLine(view);
    }
    cards.push(card);
  }

  const order: Record<ColumnId, number> = { needs: 0, working: 1, waiting: 2, done: 3 };
  // Stable: Needs you keeps the server's order for listed actions and newest first after them.
  return cards
    .map((card, index) => ({ card, index }))
    .sort((a, b) => {
      if (a.card.column !== b.card.column) return order[a.card.column] - order[b.card.column];
      if (a.card.column === 'needs') return a.index - b.index;
      return (time(b.card.at) || 0) - (time(a.card.at) || 0);
    })
    .map(({ card }) => card);
}

/**
 * Projects that exist to prove or test something, not to do work in: a name with `test`, `proof`,
 * `sandbox`, `scratch` or `playground` as a word (`testrepo` and `test-` names count too).
 */
export function isTestProject(fullName: string): boolean {
  const name = shortProject(fullName).toLowerCase();
  return (
    name.startsWith('testrepo') ||
    /(^|[-_.])(test|tests|proof|proofs|sandbox|scratch|playground)([-_.]|$)/.test(name)
  );
}

export interface BoardFilters {
  /** A project id, or `none` for tasks that belong to no project. Unset: every project. */
  project?: string;
  /** Leave out proof and test projects. */
  hideTests?: boolean;
  /** Show standing supervisors that are at rest. */
  idle?: boolean;
}

export const NO_PROJECT = 'none';

export function filterCards(
  cards: BoardCard[],
  filters: BoardFilters,
  projects: ProjectRow[]
): BoardCard[] {
  const tests = new Set(
    projects.filter((row) => isTestProject(row.full_name)).map((row) => row.id)
  );
  return cards.filter((card) => {
    if (card.idle && !filters.idle) return false;
    if (filters.project) {
      if (
        filters.project === NO_PROJECT
          ? card.projectId !== null
          : card.projectId !== filters.project
      )
        return false;
    }
    if (filters.hideTests && card.projectId && tests.has(card.projectId)) return false;
    return true;
  });
}

export interface Lane {
  id: string;
  label: string;
  cards: BoardCard[];
}

/** One lane per project, by name, with the tasks that belong to none last. Empty projects have no lane. */
export function lanesOf(cards: BoardCard[]): Lane[] {
  const lanes = new Map<string, Lane>();
  for (const card of cards) {
    const id = card.projectId ?? NO_PROJECT;
    const lane = lanes.get(id) ?? { id, label: card.project ?? 'No project', cards: [] };
    lane.cards.push(card);
    lanes.set(id, lane);
  }
  return [...lanes.values()].sort((a, b) => {
    if (a.id === NO_PROJECT) return 1;
    if (b.id === NO_PROJECT) return -1;
    return a.label.localeCompare(b.label);
  });
}

export interface ColumnView {
  id: ColumnId;
  label: string;
  /** The cards shown. For Done, the last day's, plus the older ones once asked for. */
  cards: BoardCard[];
  /** Done: how many older cards are behind "Show older". */
  older: number;
  /** Everything the column holds, shown or not. */
  total: number;
}

/** The four columns for one set of cards. */
export function columnsOf(cards: BoardCard[], showOlder: boolean): ColumnView[] {
  return COLUMNS.map(({ id, label }) => {
    const mine = cards.filter((card) => card.column === id);
    if (id !== 'done') return { id, label, cards: mine, older: 0, total: mine.length };
    const recent = mine.filter((card) => !card.older);
    const older = mine.filter((card) => card.older);
    return {
      id,
      label,
      cards: showOlder ? [...recent, ...older.slice(0, OLDER_LIMIT)] : recent,
      older: older.length,
      total: mine.length
    };
  });
}

/** The card's age, in the compact form the Inbox uses. */
export const cardAge = (card: BoardCard, now: number = Date.now()) => ageLabel(card.at, now);
