import { render, screen } from '@testing-library/react';
import {
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
  Outlet,
  RouterProvider
} from '@tanstack/react-router';
import { describe, expect, it } from 'vitest';
import type { StuckState } from '@/lib/taskState';
import { StuckBanner } from './StuckBanner';

function renderBanner(stuck: StuckState, taskId?: string) {
  const root = createRootRoute({ component: Outlet });
  const router = createRouter({
    routeTree: root.addChildren([
      createRoute({
        getParentRoute: () => root,
        path: '/',
        component: () => <StuckBanner stuck={stuck} taskId={taskId} />
      }),
      createRoute({ getParentRoute: () => root, path: '/tasks/$id', component: () => null })
    ]),
    history: createMemoryHistory({ initialEntries: ['/'] })
  });
  render(<RouterProvider router={router} />);
}

const stalled: StuckState = {
  label: 'Stalled',
  text: 'Stalled: its session showed no activity (marked 4d ago)',
  retry: true
};

describe('the stuck banner', () => {
  it('says what happened, with nothing that turns', async () => {
    renderBanner(stalled);
    const banner = await screen.findByTestId('task-stuck');
    expect(banner).toHaveTextContent('Stalled: its session showed no activity (marked 4d ago)');
    expect(banner.querySelector('.animate-spin')).toBeNull();
    expect(screen.queryByTestId('task-stuck-retry')).toBeNull();
  });

  it('leads to the task to retry when the server offers Retry and it is shown elsewhere', async () => {
    renderBanner(stalled, 'task-1');
    expect(await screen.findByTestId('task-stuck-retry')).toHaveAttribute('href', '/tasks/task-1');
  });

  it('leaves the link out when Retry is not offered', async () => {
    renderBanner({ ...stalled, retry: false }, 'task-1');
    await screen.findByTestId('task-stuck');
    expect(screen.queryByTestId('task-stuck-retry')).toBeNull();
  });
});
