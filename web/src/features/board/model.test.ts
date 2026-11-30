import { describe, expect, it } from 'vitest';
import { attentionItem, problemAttentionItem, queueItem } from '@/features/inbox/test/fixtures';
import { project } from '@/features/projects/test/fixtures';
import type { ProjectRow } from '@/features/projects/model';
import type { TaskReportRecord as TaskReport } from '@/lib/contract';
import { projection, view } from '@/test/fixtures/tasks';
import {
  buildBoard,
  columnsOf,
  DONE_WINDOW_MS,
  filterCards,
  isTestProject,
  lanesOf,
  NO_PROJECT,
  OLDER_LIMIT,
  type BoardCard
} from './model';

function report(overrides: Partial<TaskReport> = {}): TaskReport {
  return {
    task_id: 'task-1',
    attempt_id: 'attempt-1',
    request_id: 'request-1',
    summary: 'Progress.',
    outcome: 'progress',
    owner_action: null,
    evidence_refs: [],
    screenshot_ids: [],
    ...overrides
  };
}

const NOW = Date.parse('2026-11-29T12:00:00Z');
const ago = (ms: number) => new Date(NOW - ms).toISOString();
const HOUR = 60 * 60 * 1000;

const widgets = project({ id: 'p-widgets', full_name: 'acme/widgets', name: 'widgets' });
const testrepo = project({ id: 'p-test', full_name: 'acme/testrepo', name: 'testrepo' });
const projects = [widgets, testrepo] as unknown as ProjectRow[];

function board(
  tasks: ReturnType<typeof view>[],
  attention: ReturnType<typeof attentionItem>[] = []
) {
  return buildBoard({ tasks, attention, projects }, NOW);
}
const idsIn = (cards: BoardCard[], column: BoardCard['column']) =>
  cards.filter((card) => card.column === column).map((card) => card.target);

describe('buildBoard columns', () => {
  it('puts a running task in Working with its latest report as the line', () => {
    const running = view(
      { id: 't1', project_id: widgets.id, status: 'running', updated_at: ago(HOUR) },
      { reports: [report({ summary: 'Wrote the migration, running the tests.' })] }
    );
    const [card] = board([running]);
    expect(card).toMatchObject({
      column: 'working',
      tone: 'active',
      project: 'widgets',
      line: 'Wrote the migration, running the tests.'
    });
  });

  it('falls back to the status line when there is no report', () => {
    const [card] = board([view({ id: 't1', status: 'queued', updated_at: ago(HOUR) })]);
    expect(card?.line).toBe('Queued');
  });

  it('puts waiting on CI, publication or a child in Waiting', () => {
    const cards = board([
      view({ id: 'ci', status: 'waiting', reason: 'ci', updated_at: ago(HOUR) }),
      view({ id: 'kid', status: 'waiting', reason: 'awaiting_child', updated_at: ago(HOUR) })
    ]);
    expect(idsIn(cards, 'waiting')).toHaveLength(2);
    expect(cards.find((card) => card.id === 'task:ci')?.line).toBe('Waiting · awaiting CI');
  });

  it('puts a green pull request of a running task in Waiting, with its number and link', () => {
    const [card] = board([
      view(
        { id: 'pr', status: 'running', updated_at: ago(HOUR) },
        {
          projection: projection({
            pr_state: 'open',
            ci_state: 'success',
            pr_number: 41,
            pr_url: 'https://github.com/acme/widgets/pull/41'
          })
        }
      )
    ]);
    expect(card).toMatchObject({
      column: 'waiting',
      line: 'PR #41 · CI passing, waiting for review',
      pr: { number: 41, url: 'https://github.com/acme/widgets/pull/41' }
    });
  });

  it('does not link a pull request that is not an https URL', () => {
    const [card] = board([
      view(
        { id: 'pr', status: 'running' },
        { projection: projection({ pr_number: 7, pr_url: 'javascript:alert(1)' }) }
      )
    ]);
    expect(card?.pr).toEqual({ number: 7, url: null });
  });

  it('puts a held task in Waiting and says until when', () => {
    const [card] = board([
      view({
        id: 'held',
        status: 'running',
        held_until: new Date(NOW + 2 * HOUR).toISOString(),
        held_reason: 'waiting for the release',
        updated_at: ago(HOUR)
      })
    ]);
    expect(card?.column).toBe('waiting');
    expect(card?.line).toContain('Set aside until');
    expect(card?.line).toContain('waiting for the release');
  });

  it('puts a task Mainloop is recovering in Waiting, with the problem as the line', () => {
    const cards = board(
      [view({ id: 'task-1', status: 'running', updated_at: ago(HOUR) })],
      [problemAttentionItem({ task_id: 'task-1', needed: 'The session went quiet.' })]
    );
    expect(cards).toHaveLength(1);
    expect(cards[0]).toMatchObject({
      column: 'waiting',
      line: 'Mainloop is recovering: The session went quiet.'
    });
  });

  it('keeps a standing supervisor at rest apart, as idle', () => {
    const [card] = board([
      view({ id: 'sup', standing: true, mode: 'coordination', status: 'waiting', reason: 'idle' })
    ]);
    expect(card).toMatchObject({ idle: true, supervisor: true, column: 'waiting' });
  });

  it('marks a coordinating task as a supervisor', () => {
    const [card] = board([view({ id: 'c', mode: 'coordination', status: 'running' })]);
    expect(card?.supervisor).toBe(true);
  });

  it('leaves a failed task nobody can act on, and a stale failure, off the board', () => {
    const none = {
      retry: { available: false, reason: null },
      reassign: { available: false, reason: null },
      cancel: { available: false, reason: null }
    };
    expect(
      board([view({ id: 'f', status: 'failed', updated_at: ago(HOUR) }, { actions: none })])
    ).toEqual([]);
    expect(board([view({ id: 'old', status: 'failed', updated_at: ago(8 * 24 * HOUR) })])).toEqual(
      []
    );
  });
});

describe('buildBoard, Needs you', () => {
  it('makes one card for a task with several owner actions, with the recommendation', () => {
    const t = view(
      {
        id: 'task-1',
        project_id: widgets.id,
        title: 'Pick a backend',
        status: 'blocked',
        reason: 'owner_decision',
        owner_decision: { attempt_id: 'a', report_id: 'r', action: 'Use Postgres.' },
        updated_at: ago(HOUR)
      },
      { reports: [report({ summary: 'Compared two options.' })] }
    );
    const cards = board(
      [t],
      [
        attentionItem(queueItem({ id: 'q1', task_id: 'task-1' }), { needed: 'Choose a backend' }),
        attentionItem(queueItem({ id: 'q2', task_id: 'task-1' }))
      ]
    );
    expect(cards).toHaveLength(1);
    expect(cards[0]).toMatchObject({
      column: 'needs',
      tone: 'attention',
      reason: 'Choose a backend',
      action: 'Use Postgres.',
      more: 1,
      project: 'widgets'
    });
  });

  it('lists a task that needs a decision `/attention` does not name', () => {
    const [card] = board([view({ id: 'f', status: 'failed', updated_at: ago(HOUR) })]);
    expect(card).toMatchObject({
      column: 'needs',
      reason: 'Failed: retry, reassign or cancel'
    });
  });

  it('lists a green pull request waiting to be merged by the owner', () => {
    const [card] = board([
      view(
        { id: 'p', status: 'waiting', reason: 'publication', updated_at: ago(HOUR) },
        { projection: projection({ pr_state: 'open', ci_state: 'success', pr_number: 9 }) }
      )
    ]);
    expect(card).toMatchObject({
      column: 'needs',
      reason: 'PR #9 is green and waits for you to merge'
    });
  });

  it('shows an owner action that names no task as an Inbox card', () => {
    const cards = board(
      [],
      [attentionItem(queueItem({ id: 'q9', task_id: null, title: 'Review the plan' }))]
    );
    expect(cards).toHaveLength(1);
    expect(cards[0]).toMatchObject({
      column: 'needs',
      title: 'Review the plan',
      target: { kind: 'inbox', item: 'q9' }
    });
  });

  it('lists Needs you before the rest, and a held task that needs a decision is not listed twice', () => {
    const cards = board([
      view({ id: 'w', status: 'running', updated_at: ago(HOUR) }),
      view({ id: 'n', status: 'blocked', reason: 'owner_decision', updated_at: ago(2 * HOUR) })
    ]);
    expect(cards.map((card) => card.id)).toEqual(['task:n', 'task:w']);
  });
});

describe('Done', () => {
  const done = [
    view({ id: 'new', status: 'completed', updated_at: ago(HOUR) }),
    view({ id: 'cancelled', status: 'cancelled', updated_at: ago(DONE_WINDOW_MS - HOUR) }),
    view({ id: 'old', status: 'completed', updated_at: ago(DONE_WINDOW_MS + HOUR) })
  ];

  it('holds the last day, and marks older work', () => {
    const cards = board(done);
    expect(cards.map((card) => [card.id, card.older])).toEqual([
      ['task:new', false],
      ['task:cancelled', false],
      ['task:old', true]
    ]);
  });

  it('shows only the last day until older work is asked for', () => {
    const cards = board(done);
    const closed = columnsOf(cards, false).find((column) => column.id === 'done')!;
    expect(closed.cards.map((card) => card.id)).toEqual(['task:new', 'task:cancelled']);
    expect(closed.older).toBe(1);
    const open = columnsOf(cards, true).find((column) => column.id === 'done')!;
    expect(open.cards).toHaveLength(3);
  });

  it('caps the older work it brings in', () => {
    const many = Array.from({ length: OLDER_LIMIT + 5 }, (_, i) =>
      view({ id: `o${i}`, status: 'completed', updated_at: ago(DONE_WINDOW_MS + (i + 1) * HOUR) })
    );
    const column = columnsOf(board(many), true).find((each) => each.id === 'done')!;
    expect(column.cards).toHaveLength(OLDER_LIMIT);
    expect(column.older).toBe(OLDER_LIMIT + 5);
  });
});

describe('filters and lanes', () => {
  const tasks = [
    view({ id: 'a', project_id: widgets.id, status: 'running' }),
    view({ id: 'b', project_id: testrepo.id, status: 'running' }),
    view({ id: 'c', project_id: null, status: 'running' }),
    view({ id: 's', project_id: widgets.id, standing: true, status: 'waiting', reason: 'idle' })
  ];
  const cards = board(tasks);
  const ids = (list: BoardCard[]) => list.map((card) => card.id).sort();

  it('shows every project by default, without idle supervisors', () => {
    expect(ids(filterCards(cards, {}, projects))).toEqual(['task:a', 'task:b', 'task:c']);
  });

  it('narrows to one project, or to tasks with none', () => {
    expect(ids(filterCards(cards, { project: widgets.id }, projects))).toEqual(['task:a']);
    expect(ids(filterCards(cards, { project: NO_PROJECT }, projects))).toEqual(['task:c']);
  });

  it('leaves out test projects on request', () => {
    expect(ids(filterCards(cards, { hideTests: true }, projects))).toEqual(['task:a', 'task:c']);
  });

  it('shows idle supervisors on request', () => {
    expect(ids(filterCards(cards, { idle: true }, projects))).toContain('task:s');
  });

  it('recognises proof and test projects by name', () => {
    expect(isTestProject('oldsj/testrepo')).toBe(true);
    expect(isTestProject('acme/test-fixtures')).toBe(true);
    expect(isTestProject('acme/ios-proof')).toBe(true);
    expect(isTestProject('acme/widgets')).toBe(false);
    expect(isTestProject('acme/latest')).toBe(false);
    expect(isTestProject('acme/contest')).toBe(false);
  });

  it('makes a lane per project by name, tasks with no project last', () => {
    const lanes = lanesOf(filterCards(cards, {}, projects));
    expect(lanes.map((lane) => lane.label)).toEqual(['testrepo', 'widgets', 'No project']);
    expect(lanes.map((lane) => lane.cards.length)).toEqual([1, 1, 1]);
  });
});
