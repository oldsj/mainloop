import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { render, screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { HttpResponse } from 'msw';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { connection } from '@/api';
import { server } from '@/test/msw/server';
import { portsFromDraft, PreviewPortsSection } from './PreviewPortsSection';
import { previewPortsRead, previewPortsWrite, problem } from './test/handlers';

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
  return render(
    <QueryClientProvider client={queryClient}>
      <PreviewPortsSection projectId="project-a" />
    </QueryClientProvider>
  );
}

function controls() {
  const section = screen.getByTestId('preview-ports');
  return {
    ports: within(section).getByRole('textbox', {
      name: 'Preview ports, one name=number per line'
    }),
    save: within(section).getByRole('button', { name: /Save|Saving…/ })
  };
}

describe('portsFromDraft', () => {
  it('reads one name=number per line', () => {
    expect(portsFromDraft(' web=3000 \n\napi = 8080')).toEqual({
      ports: [
        { name: 'web', number: 3000 },
        { name: 'api', number: 8080 }
      ],
      error: null
    });
    expect(portsFromDraft('')).toEqual({ ports: [], error: null });
  });

  it('refuses what the server would', () => {
    expect(portsFromDraft('Web=3000').error).toMatch(/"Web=3000" is not a port/);
    expect(portsFromDraft('web=0').error).toMatch(/is not a port/);
    expect(portsFromDraft('web=65536').error).toMatch(/is not a port/);
    expect(portsFromDraft('3000').error).toMatch(/is not a port/);
    expect(portsFromDraft('web=3000\napi=3000').error).toBe(
      'Each port needs its own name and number.'
    );
    expect(portsFromDraft('web=3000\nweb=3001').error).toBe(
      'Each port needs its own name and number.'
    );
    expect(
      portsFromDraft(Array.from({ length: 17 }, (_, i) => `p${i}=${3000 + i}`).join('\n')).error
    ).toBe('At most 16 ports; this has 17.');
  });
});

describe('preview ports section', () => {
  it('says when no ports are declared', async () => {
    server.use(previewPortsRead(() => HttpResponse.json({ ports: [] })));
    renderSection();
    expect(await screen.findByText('No preview ports.')).toBeInTheDocument();
    expect(controls().save).toBeDisabled();
  });

  it('saves the ports and shows them', async () => {
    let body: Record<string, unknown> | undefined;
    server.use(
      previewPortsRead(() => HttpResponse.json({ ports: [] })),
      previewPortsWrite(async ({ request }) => {
        body = (await request.json()) as Record<string, unknown>;
        return HttpResponse.json(body);
      })
    );
    const user = userEvent.setup();
    renderSection();
    await screen.findByText('No preview ports.');
    await user.type(controls().ports, 'web=3000{Enter}api=8080');
    await user.click(controls().save);
    expect(await screen.findByText('Preview ports: web 3000, api 8080')).toBeInTheDocument();
    expect(body).toEqual({
      ports: [
        { name: 'web', number: 3000 },
        { name: 'api', number: 8080 }
      ]
    });
    expect(controls().save).toBeDisabled();
  });

  it('removes every port with an empty draft', async () => {
    let body: Record<string, unknown> | undefined;
    server.use(
      previewPortsRead(() => HttpResponse.json({ ports: [{ name: 'web', number: 3000 }] })),
      previewPortsWrite(async ({ request }) => {
        body = (await request.json()) as Record<string, unknown>;
        return HttpResponse.json(body);
      })
    );
    const user = userEvent.setup();
    renderSection();
    expect(await screen.findByText('Preview ports: web 3000')).toBeInTheDocument();
    await user.clear(controls().ports);
    await user.click(controls().save);
    expect(await screen.findByText('No preview ports.')).toBeInTheDocument();
    expect(body).toEqual({ ports: [] });
  });

  it('keeps a draft the server would refuse from being sent', async () => {
    let writes = 0;
    server.use(
      previewPortsRead(() => HttpResponse.json({ ports: [] })),
      previewPortsWrite(() => {
        writes += 1;
        return HttpResponse.json({ ports: [] });
      })
    );
    const user = userEvent.setup();
    renderSection();
    await screen.findByText('No preview ports.');
    await user.type(controls().ports, 'web=99999');
    expect(screen.getByRole('alert')).toHaveTextContent('"web=99999" is not a port.');
    expect(controls().save).toBeDisabled();
    expect(writes).toBe(0);
  });

  it('shows a refused save and keeps the draft', async () => {
    server.use(
      previewPortsRead(() => HttpResponse.json({ ports: [] })),
      previewPortsWrite(problem(422, 'ports must be unique'))
    );
    const user = userEvent.setup();
    renderSection();
    await screen.findByText('No preview ports.');
    await user.type(controls().ports, 'web=3000');
    await user.click(controls().save);
    expect(await screen.findByRole('alert')).toHaveTextContent('ports must be unique');
    expect(controls().ports).toHaveValue('web=3000');
  });

  it('offers a retry when the read fails', async () => {
    server.use(previewPortsRead(problem(500, 'boom')));
    renderSection();
    expect(await screen.findByText("Couldn't load the preview ports.")).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Retry loading preview ports' })).toBeInTheDocument();
  });

  it('refuses a read that breaks the contract', async () => {
    server.use(previewPortsRead(() => HttpResponse.json({ ports: [{ name: 'web' }] })));
    renderSection();
    expect(
      await screen.findByText('Mainloop sent preview ports that do not match the contract.')
    ).toBeInTheDocument();
    expect(screen.queryByRole('textbox')).not.toBeInTheDocument();
  });
});
