import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import {
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
  Outlet,
  RouterProvider
} from '@tanstack/react-router';
import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { http, HttpResponse } from 'msw';
import { describe, expect, it, vi } from 'vitest';
import { API_URL } from '@/api/config';
import { attentionItem, queueItem } from '@/features/inbox/test/fixtures';
import { project } from '@/features/projects/test/fixtures';
import { Route } from '@/routes/board';
import { server } from '@/test/msw/server';
import { projection, view } from '@/test/fixtures/tasks';

// The page's reads would otherwise queue behind the app's read limiter. See fastReads.ts.
vi.mock('@/api/middleware', async (importOriginal) => {
  const { withFastReads } = await import('@/features/sessions/test/fastReads');
  return withFastReads(await importOriginal());
});

const HOUR = 60 * 60 * 1000;
const ago = (ms: number) => new Date(Date.now() - ms).toISOString();

const widgets = project({ id: 'p-widgets', full_name: 'acme/widgets', name: 'widgets' });
const testrepo = project({ id: 'p-test', full_name: 'acme/testrepo', name: 'testrepo' });

const tasks = [
  view({
    id: 'ask',
    project_id: widgets.id,
    title: 'Pick a queue backend',
    status: 'blocked',
    reason: 'owner_decision',
    owner_decision: { attempt_id: 'a', report_id: 'r', action: 'Use Postgres.' },
    updated_at: ago(HOUR)
  }),
  view({
    id: 'run',
    project_id: widgets.id,
    title: 'Add a retry button',
    status: 'running',
    updated_at: ago(2 * HOUR)
  }),
  view(
    {
      id: 'ci',
      project_id: widgets.id,
      title: 'Bump the base image',
      status: 'waiting',
      reason: 'ci',
      updated_at: ago(3 * HOUR)
    },
    {
      projection: projection({
        pr_number: 12,
        pr_url: 'https://github.com/acme/widgets/pull/12',
        pr_state: 'open',
        ci_state: 'pending'
      })
    }
  ),
  view({
    id: 'done',
    project_id: testrepo.id,
    title: 'Proof run',
    status: 'completed',
    updated_at: ago(HOUR)
  }),
  view({
    id: 'older',
    project_id: widgets.id,
    title: 'Ship docs',
    status: 'completed',
    updated_at: ago(3 * 24 * HOUR)
  })
];

function renderBoard(path = '/board', list = tasks) {
  server.use(
    http.get(`${API_URL}/tasks`, () => HttpResponse.json(list)),
    http.get(`${API_URL}/projects`, () => HttpResponse.json([widgets, testrepo])),
    http.get(`${API_URL}/attention`, () =>
      HttpResponse.json({
        count: 1,
        sessions: [],
        items: [
          attentionItem(queueItem({ id: 'q1', task_id: 'ask' }), {
            needed: 'Choose a queue backend'
          })
        ]
      })
    )
  );
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } }
  });
  const root = createRootRoute({ component: Outlet });
  const route = Route.update({
    id: '/board',
    path: '/board',
    getParentRoute: () => root
  } as never);
  const router = createRouter({
    routeTree: root.addChildren([
      route,
      createRoute({
        getParentRoute: () => root,
        path: '/',
        component: () => <p>Home</p>
      }),
      createRoute({
        getParentRoute: () => root,
        path: '/tasks/$id',
        component: () => <p>Task page</p>
      })
    ]),
    history: createMemoryHistory({ initialEntries: [path] })
  });
  render(
    <QueryClientProvider client={queryClient}>
      <RouterProvider router={router} />
    </QueryClientProvider>
  );
  return { router };
}

const column = (name: string) => screen.findByRole('region', { name });

describe('BoardPage', () => {
  it('sorts tasks into Needs you, Working, Waiting and Done', async () => {
    renderBoard();
    const needs = await column('Needs you');
    expect(within(needs).getByText('Pick a queue backend')).toBeInTheDocument();
    expect(within(needs).getByText('Choose a queue backend')).toBeInTheDocument();
    expect(within(needs).getByText('Recommended: Use Postgres.')).toBeInTheDocument();
    expect(within(await column('Working')).getByText('Add a retry button')).toBeInTheDocument();
    const waiting = await column('Waiting');
    expect(within(waiting).getByText('Bump the base image')).toBeInTheDocument();
    expect(within(waiting).getByText('Waiting · awaiting CI')).toBeInTheDocument();
    // A card carries its project and a link to its pull request.
    expect(within(waiting).getByText('widgets')).toBeInTheDocument();
    expect(within(waiting).getByRole('link', { name: 'PR #12 (opens GitHub)' })).toHaveAttribute(
      'href',
      'https://github.com/acme/widgets/pull/12'
    );
  });

  it('keeps Done closed, and opens it with the last day first and older work on request', async () => {
    const user = userEvent.setup();
    renderBoard();
    const done = await column('Done');
    const toggle = within(done).getByRole('button', { name: /^Done/ });
    expect(toggle).toHaveAttribute('aria-expanded', 'false');
    expect(within(done).queryByText('Proof run')).not.toBeInTheDocument();

    await user.click(toggle);
    expect(toggle).toHaveAttribute('aria-expanded', 'true');
    expect(within(done).getByText('Proof run')).toBeInTheDocument();
    expect(within(done).queryByText('Ship docs')).not.toBeInTheDocument();

    await user.click(within(done).getByRole('button', { name: 'Show older (1)' }));
    expect(within(done).getByText('Ship docs')).toBeInTheDocument();
    await user.click(within(done).getByRole('button', { name: 'Hide older' }));
    expect(within(done).queryByText('Ship docs')).not.toBeInTheDocument();
  });

  it('opens a task from its card', async () => {
    const user = userEvent.setup();
    const { router } = renderBoard();
    await user.click(await screen.findByRole('link', { name: 'Add a retry button' }));
    await waitFor(() => expect(router.state.location.pathname).toBe('/tasks/run'));
  });

  it('filters by project, from the URL and from the control', async () => {
    const user = userEvent.setup();
    const { router } = renderBoard(`/board?project=${widgets.id}&hideTests=true`);
    await screen.findByText('Add a retry button');
    expect(screen.getByRole('combobox', { name: 'Project' })).toHaveValue(widgets.id);
    expect(screen.getByRole('checkbox', { name: 'Hide test projects' })).toBeChecked();

    await user.selectOptions(screen.getByRole('combobox', { name: 'Project' }), testrepo.id);
    await waitFor(() =>
      expect(router.state.location.search).toMatchObject({ project: testrepo.id })
    );
    expect(screen.queryByText('Add a retry button')).not.toBeInTheDocument();
  });

  it('hides test projects on request', async () => {
    const user = userEvent.setup();
    renderBoard();
    const done = await column('Done');
    await user.click(within(done).getByRole('button', { name: /^Done/ }));
    expect(within(done).getByText('Proof run')).toBeInTheDocument();
    await user.click(screen.getByRole('checkbox', { name: 'Hide test projects' }));
    await waitFor(() => expect(screen.queryByText('Proof run')).not.toBeInTheDocument());
  });

  it('groups into a lane per project', async () => {
    const user = userEvent.setup();
    renderBoard();
    await screen.findByText('Add a retry button');
    expect(screen.queryAllByTestId('board-lane')).toHaveLength(0);
    await user.click(screen.getByRole('checkbox', { name: 'One lane per project' }));
    const lanes = await screen.findAllByTestId('board-lane');
    expect(lanes.map((lane) => lane.getAttribute('aria-label'))).toEqual([
      'testrepo lane',
      'widgets lane'
    ]);
    const lane = within(lanes[1]!);
    expect(lane.getByText('Add a retry button')).toBeInTheDocument();
    expect(lane.queryByText('Proof run')).not.toBeInTheDocument();
  });

  it('offers no way to move a card', async () => {
    renderBoard();
    await screen.findByText('Add a retry button');
    expect(document.querySelector('[draggable="true"]')).toBeNull();
  });

  it('says why when the board cannot be read', async () => {
    server.use(
      http.get(`${API_URL}/tasks`, () => HttpResponse.json({ detail: 'no' }, { status: 500 }))
    );
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const root = createRootRoute({ component: Outlet });
    const route = Route.update({
      id: '/board',
      path: '/board',
      getParentRoute: () => root
    } as never);
    const router = createRouter({
      routeTree: root.addChildren([route]),
      history: createMemoryHistory({ initialEntries: ['/board'] })
    });
    render(
      <QueryClientProvider client={queryClient}>
        <RouterProvider router={router} />
      </QueryClientProvider>
    );
    expect(await screen.findByText('The board could not be loaded.')).toBeInTheDocument();
  });
});
