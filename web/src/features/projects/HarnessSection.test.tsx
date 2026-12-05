import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse } from 'msw';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { connection } from '@/api';
import { server } from '@/test/msw/server';
import { HarnessSection } from './HarnessSection';
import { harness } from './test/fixtures';
import { harnessRead, harnessWrite, problem } from './test/handlers';

// The section makes its reads through the app's limiter, which the tests skip. See fastReads.ts.
vi.mock('@/api/middleware', async (importOriginal) => {
  const { withFastReads } = await import('@/features/sessions/test/fastReads');
  return withFastReads(await importOriginal());
});

afterEach(async () => {
  await connection.check();
});

function renderSection() {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } }
  });
  render(
    <QueryClientProvider client={queryClient}>
      <HarnessSection projectId="project-a" />
    </QueryClientProvider>
  );
  return queryClient;
}

const section = () => within(screen.getByTestId('project-harness'));
const field = () => section().getByRole('combobox', { name: 'Harness' });

describe('the project’s Harness', () => {
  it('says the project has none, and offers the declared names and none', async () => {
    // Given a project on no Harness, with two declared
    server.use(harnessRead(() => HttpResponse.json(harness())));
    renderSection();

    // Then the section says it runs on the provider's default workspace
    expect(await section().findByTestId('project-harness-current')).toHaveTextContent(
      'Current: None: the provider’s default workspace'
    );
    // And the select offers none and each declared name, in order, with nothing to save yet
    const options = within(field()).getAllByRole('option');
    expect(options.map((option) => option.textContent)).toEqual([
      'None: the provider’s default workspace',
      'mainloop-dev',
      'widgets-gpu'
    ]);
    expect(field()).toHaveValue('');
    expect(section().getByRole('button', { name: 'Save Harness' })).toBeDisabled();
    expect(
      section().getByText('Only workspaces created afterwards use it; running ones keep theirs.')
    ).toBeInTheDocument();
  });

  it('picks a declared Harness, and shows the answer without a second read', async () => {
    const user = userEvent.setup();
    const bodies: unknown[] = [];
    let reads = 0;
    server.use(
      harnessRead(() => {
        reads += 1;
        return HttpResponse.json(harness());
      }),
      harnessWrite(async ({ request }) => {
        bodies.push(await request.json());
        return HttpResponse.json(harness({ harness: 'mainloop-dev' }));
      })
    );
    renderSection();

    // When the owner picks mainloop-dev and saves
    await user.selectOptions(
      await section().findByRole('combobox', { name: 'Harness' }),
      'mainloop-dev'
    );
    await user.click(section().getByRole('button', { name: 'Save Harness' }));

    // Then the write names it, and the section shows the write's own answer
    await waitFor(() => expect(bodies).toEqual([{ harness: 'mainloop-dev' }]));
    expect(await section().findByText('Current: mainloop-dev')).toBeInTheDocument();
    expect(field()).toHaveValue('mainloop-dev');
    expect(reads).toBe(1);
  });

  it('returns to none by sending null', async () => {
    const user = userEvent.setup();
    const bodies: unknown[] = [];
    server.use(
      harnessRead(() => HttpResponse.json(harness({ harness: 'widgets-gpu' }))),
      harnessWrite(async ({ request }) => {
        bodies.push(await request.json());
        return HttpResponse.json(harness());
      })
    );
    renderSection();

    await user.selectOptions(
      await section().findByRole('combobox', { name: 'Harness' }),
      'None: the provider’s default workspace'
    );
    await user.click(section().getByRole('button', { name: 'Save Harness' }));

    await waitFor(() => expect(bodies).toEqual([{ harness: null }]));
    expect(await section().findByTestId('project-harness-current')).toHaveTextContent(
      'Current: None: the provider’s default workspace'
    );
  });

  it('keeps a saved name the operator no longer declares visible', async () => {
    server.use(harnessRead(() => HttpResponse.json(harness({ harness: 'retired' }))));
    renderSection();

    expect(await section().findByText('Current: retired')).toBeInTheDocument();
    expect(field()).toHaveValue('retired');
    expect(
      within(field()).getByRole('option', { name: 'retired (no longer declared)' })
    ).toBeInTheDocument();
  });

  it('keeps the saved Harness and says why when the server refuses the name', async () => {
    const user = userEvent.setup();
    server.use(
      harnessRead(() => HttpResponse.json(harness())),
      harnessWrite(problem(422, 'unknown harness "widgets-gpu"'))
    );
    renderSection();

    await user.selectOptions(
      await section().findByRole('combobox', { name: 'Harness' }),
      'widgets-gpu'
    );
    await user.click(section().getByRole('button', { name: 'Save Harness' }));

    expect(await section().findByRole('alert')).toHaveTextContent(
      'unknown harness "widgets-gpu". The Harness was not changed.'
    );
    expect(section().getByTestId('project-harness-current')).toHaveTextContent(
      'Current: None: the provider’s default workspace'
    );
    // What the owner picked is still there to change.
    expect(field()).toHaveValue('widgets-gpu');
  });

  it('says it could not load, with a way to try again', async () => {
    const user = userEvent.setup();
    let fail = true;
    server.use(
      harnessRead(() =>
        fail ? HttpResponse.json({ detail: 'boom' }, { status: 500 }) : HttpResponse.json(harness())
      )
    );
    renderSection();

    expect(await section().findByText('Could not load the Harness.')).toBeInTheDocument();

    fail = false;
    await user.click(section().getByRole('button', { name: 'Try again' }));
    expect(await section().findByTestId('project-harness-current')).toBeInTheDocument();
  });
});
