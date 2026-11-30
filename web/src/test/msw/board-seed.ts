/**
 * Fake data for the Board (`/board`): three projects (one of them a proof project) with tasks in
 * every column, a pull request waiting on review, one waiting on CI, a task set aside, an owner
 * action that names no task, and finished work from today and from last week. Every name is
 * invented. Load it with `?seed=board` on first load, or `VITE_MSW_SEED=board`; it goes before the
 * defaults, so it wins over their empty lists. Tests never load it.
 */
import { http, HttpResponse } from 'msw';
import { API_URL } from '@/api/config';
import { attentionItem, queueItem } from '@/features/inbox/test/fixtures';
import { project } from '@/features/projects/test/fixtures';
import type { TaskReportRecord } from '@/lib/contract';
import { projection, view } from '@/test/fixtures/tasks';

const url = (path: string) => `${API_URL}${path}`;
const MIN = 60 * 1000;
const HOUR = 60 * MIN;
const DAY = 24 * HOUR;

/** Whether this load asked for the board seed. */
export function boardSeedRequested(): boolean {
  return (
    import.meta.env.VITE_MSW_SEED === 'board' ||
    new URLSearchParams(window.location.search).get('seed') === 'board'
  );
}

function report(
  taskId: string,
  summary: string,
  ownerAction: string | null = null
): TaskReportRecord {
  return {
    task_id: taskId,
    attempt_id: 'attempt-1',
    request_id: `request-${taskId}`,
    summary,
    outcome: ownerAction ? 'blocked' : 'progress',
    owner_action: ownerAction,
    evidence_refs: [],
    screenshot_ids: []
  };
}

export function boardSeed() {
  const ago = (ms: number) => new Date(Date.now() - ms).toISOString();
  const widgets = project({
    id: 'project-widgets',
    owner: 'acme',
    name: 'widgets',
    full_name: 'acme/widgets'
  });
  const infra = project({
    id: 'project-infra',
    owner: 'acme',
    name: 'infra',
    full_name: 'acme/infra'
  });
  const testrepo = project({
    id: 'project-test',
    owner: 'acme',
    name: 'testrepo',
    full_name: 'acme/testrepo'
  });

  const pickBackend = view(
    {
      id: 'task-backend',
      project_id: widgets.id,
      title: 'Pick a queue backend',
      status: 'blocked',
      reason: 'owner_decision',
      owner_decision: {
        attempt_id: 'attempt-1',
        report_id: 'report-1',
        action: 'Use Postgres with one row per intent; it needs no new service.'
      },
      updated_at: ago(12 * MIN)
    },
    { reports: [report('task-backend', 'Compared Postgres, Redis and NATS for the intent queue.')] }
  );
  const mergeIt = view(
    {
      id: 'task-retry',
      project_id: widgets.id,
      title: 'Add a retry button to the task page',
      status: 'waiting',
      reason: 'publication',
      updated_at: ago(40 * MIN)
    },
    {
      projection: projection({
        pr_number: 41,
        pr_url: 'https://github.com/acme/widgets/pull/41',
        pr_state: 'open',
        ci_state: 'success'
      })
    }
  );
  const migrate = view(
    {
      id: 'task-migrate',
      project_id: widgets.id,
      title: 'Migrate the intent table',
      status: 'running',
      updated_at: ago(4 * MIN)
    },
    { reports: [report('task-migrate', 'Wrote the up migration; running it against a copy.')] }
  );
  const rotate = view({
    id: 'task-rotate',
    project_id: infra.id,
    parent_task_id: 'task-supervisor',
    title: 'Rotate the registry token',
    status: 'running',
    updated_at: ago(25 * MIN)
  });
  const supervisor = view({
    id: 'task-supervisor',
    project_id: infra.id,
    title: 'Registry hardening',
    mode: 'coordination',
    status: 'waiting',
    reason: 'awaiting_child',
    updated_at: ago(30 * MIN)
  });
  const ci = view(
    {
      id: 'task-image',
      project_id: widgets.id,
      title: 'Bump the base image',
      status: 'waiting',
      reason: 'ci',
      updated_at: ago(2 * HOUR)
    },
    {
      projection: projection({
        pr_number: 40,
        pr_url: 'https://github.com/acme/widgets/pull/40',
        pr_state: 'open',
        ci_state: 'pending'
      })
    }
  );
  const review = view(
    {
      id: 'task-docs',
      project_id: infra.id,
      title: 'Document the backup restore',
      status: 'running',
      updated_at: ago(3 * HOUR)
    },
    {
      projection: projection({
        pr_number: 17,
        pr_url: 'https://github.com/acme/infra/pull/17',
        pr_state: 'open',
        ci_state: 'success'
      })
    }
  );
  const held = view({
    id: 'task-held',
    project_id: infra.id,
    title: 'Upgrade the ingress controller',
    status: 'running',
    held_until: new Date(Date.now() + 5 * HOUR).toISOString(),
    held_reason: 'after the release window',
    updated_at: ago(5 * HOUR)
  });
  const standing = view({
    id: 'task-standing',
    project_id: widgets.id,
    title: 'Supervisor of acme/widgets',
    mode: 'coordination',
    standing: true,
    status: 'waiting',
    reason: 'idle',
    updated_at: ago(DAY)
  });
  const proof = view({
    id: 'task-proof',
    project_id: testrepo.id,
    title: 'Proof: push a branch',
    status: 'running',
    updated_at: ago(8 * MIN)
  });
  const shipped = view({
    id: 'task-shipped',
    project_id: widgets.id,
    title: 'Ship the docs site',
    status: 'completed',
    updated_at: ago(6 * HOUR)
  });
  const dropped = view({
    id: 'task-dropped',
    project_id: infra.id,
    title: 'Try the alternate registry',
    status: 'cancelled',
    updated_at: ago(9 * HOUR)
  });
  const last = view({
    id: 'task-last-week',
    project_id: widgets.id,
    title: 'Clean up the old fixtures',
    status: 'completed',
    updated_at: ago(6 * DAY)
  });
  const tasks = [
    pickBackend,
    mergeIt,
    migrate,
    rotate,
    supervisor,
    ci,
    review,
    held,
    standing,
    proof,
    shipped,
    dropped,
    last
  ];
  const plan = queueItem({
    id: 'q-plan',
    task_id: null,
    item_type: 'plan_review',
    title: 'Review the plan for storage',
    content: 'Plan: keep queue state in Postgres, one row per intent.',
    options: ['Approve', 'Revise'],
    created_at: ago(20 * MIN)
  });
  const attention = {
    sessions: [],
    items: [
      {
        id: 'att-backend',
        kind: 'owner_decision' as const,
        title: pickBackend.task.title,
        needed: 'Choose where the intent queue lives.',
        href: `/tasks/${pickBackend.task.id}`,
        session_ids: [],
        task_id: pickBackend.task.id,
        queue_item: null
      },
      attentionItem(plan)
    ]
  };

  const handlers = [
    http.get(url('/attention'), () =>
      HttpResponse.json({ ...attention, count: attention.items.length })
    ),
    http.get(url('/tasks'), () => HttpResponse.json(tasks)),
    http.get(url('/tasks/:task_id'), ({ params }) => {
      const found = tasks.find((each) => each.task.id === params.task_id);
      return found
        ? HttpResponse.json(found)
        : HttpResponse.json({ detail: 'Task not found' }, { status: 404 });
    }),
    http.get(url('/projects'), () => HttpResponse.json([widgets, infra, testrepo]))
  ];
  return { handlers };
}
