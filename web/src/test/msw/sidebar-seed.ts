/**
 * Fictional data for the sidebar's agent column, served by the local stack and the browser tests
 * (`web/e2e/sidebar.spec.ts`): two projects with a standing supervisor each. `acme/widgets` has
 * seven workers in flight (one failed, one waiting on a pull request, one just finished), one that
 * needs the owner, and finished work from minutes to days ago. `acme/infra` has only its supervisor
 * at rest and two finished tasks, so it collapses to its name and its supervisor.
 *
 * Times are relative to now, so the grace period for a finished task is the real one.
 */
import { http, HttpResponse } from 'msw';
import { API_URL } from '@/api/config';
import { attentionItem, queueItem } from '@/features/inbox/test/fixtures';
import { project } from '@/features/projects/test/fixtures';
import { session } from '@/features/sessions/test/fixtures';
import { attempt, projection, view } from '@/test/fixtures/tasks';
import { testSeen } from './handlers';

const url = (path: string) => `${API_URL}${path}`;
const MINUTE = 60_000;
const DAY = 24 * 60 * MINUTE;

export function sidebarSeed() {
  const ago = (ms: number) => new Date(Date.now() - ms).toISOString();
  // The owner's record began a week ago, so what finished since is "not looked at" until opened.
  testSeen.begin({ since: Date.now() - 7 * DAY, lastVisit: Date.now() - DAY });

  const widgets = project({ id: 'project-widgets', open_pr_count: 0 });
  const infra = project({
    id: 'project-infra',
    owner: 'acme',
    name: 'infra',
    full_name: 'acme/infra',
    open_pr_count: 0
  });

  const supervisorActions = {
    retry: { available: true, reason: null },
    reassign: { available: false, reason: 'standing_supervisor' as const },
    cancel: { available: false, reason: 'standing_supervisor' as const }
  };
  const standing = (id: string, projectId: string, name: string) =>
    view(
      {
        id,
        project_id: projectId,
        title: `Supervisor of ${name}`,
        mode: 'coordination',
        standing: true,
        status: 'waiting',
        reason: 'idle',
        created_at: ago(30 * DAY),
        updated_at: ago(2 * MINUTE)
      },
      {
        attempts: [attempt({ task_id: id, session_id: `session-${id}` })],
        actions: supervisorActions
      }
    );

  let n = 0;
  const worker = (
    title: string,
    rest: Parameters<typeof view>[0] = {},
    extra: Parameters<typeof view>[1] = {}
  ) => {
    const id = `task-sb-${String(++n).padStart(2, '0')}`;
    return view(
      {
        id,
        project_id: widgets.id,
        title,
        status: 'running',
        created_at: ago((40 - n) * MINUTE),
        updated_at: ago(3 * MINUTE),
        ...rest
      },
      { attempts: [attempt({ task_id: id, session_id: `session-${id}` })], ...extra }
    );
  };

  const supervisor = standing('task-sb-widgets', widgets.id, 'acme/widgets');
  const infraSupervisor = standing('task-sb-infra', infra.id, 'acme/infra');
  const needs = worker('Pick a region for the cache', {
    status: 'failed',
    reason: 'owner_decision',
    updated_at: ago(4 * MINUTE)
  });
  const tasks = [
    supervisor,
    infraSupervisor,
    worker('Pick a queue backend'),
    needs,
    worker(
      'Add a retry button to the task page',
      { status: 'waiting', reason: 'ci' },
      { projection: projection({ pr_state: 'open', pr_number: 41, ci_state: 'pending' }) }
    ),
    worker('Fix the flaky upload test', { status: 'failed', updated_at: ago(18 * MINUTE) }),
    worker('Rotate the registry token'),
    worker('Bump the base image'),
    worker('Tidy the CI cache', { status: 'queued' }),
    worker('Prune stale branches'),
    // Finished a moment ago and not opened: still in the list, until it is opened or ten minutes pass.
    worker('Update the changelog', { status: 'completed', updated_at: ago(3 * MINUTE) }),
    // Finished past the grace period, and long ago: behind "done".
    worker('Ship the docs', { status: 'completed', updated_at: ago(40 * MINUTE) }),
    worker('[proof gap-audit] fetch + review + card', {
      mode: 'coordination',
      status: 'completed',
      updated_at: ago(2 * DAY)
    }),
    worker('Backfill idempotency keys', { status: 'cancelled', updated_at: ago(2 * DAY) }),
    view({
      id: 'task-sb-infra-1',
      project_id: infra.id,
      title: 'Bump the ingress chart',
      status: 'completed',
      updated_at: ago(3 * DAY)
    }),
    view({
      id: 'task-sb-infra-2',
      project_id: infra.id,
      title: 'Rotate the signing key',
      status: 'completed',
      updated_at: ago(5 * DAY)
    })
  ];

  const attention = {
    sessions: [],
    items: [
      {
        ...attentionItem(
          queueItem({
            id: 'q-region',
            task_id: needs.task.id,
            title: 'Pick a region for the cache',
            content: 'Choose eu or us'
          })
        ),
        kind: 'owner_decision',
        needed: 'Choose eu or us',
        href: `/tasks/${needs.task.id}`,
        task_id: needs.task.id,
        queue_item: null
      }
    ]
  };
  const handlers = [
    http.get(url('/attention'), () => HttpResponse.json({ ...attention, count: 1 })),
    http.get(url('/projects'), () => HttpResponse.json([widgets, infra])),
    http.get(url('/tasks'), () => HttpResponse.json(tasks)),
    http.get(url('/tasks/:task_id'), ({ params }) => {
      const found = tasks.find((candidate) => candidate.task.id === params.task_id);
      // Not one of these: fall through to the next handler.
      return found ? HttpResponse.json(found) : undefined;
    }),
    http.get(url('/sessions/:session_id'), ({ params }) => {
      const owner = tasks.find((candidate) =>
        candidate.attempts.some((each) => each.session_id === params.session_id)
      );
      return owner
        ? HttpResponse.json(
            session({
              id: String(params.session_id),
              title: owner.task.title,
              project_id: owner.task.project_id
            })
          )
        : undefined;
    })
  ];
  return { handlers, tasks };
}
