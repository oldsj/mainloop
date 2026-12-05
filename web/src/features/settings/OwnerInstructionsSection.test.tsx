import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { render, screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { connection } from '@/api';
import { API_URL } from '@/api/config';
import { ownerInstructionsHandlers } from '@/test/msw/handlers';
import { server } from '@/test/msw/server';
import { OwnerInstructionsSection } from './OwnerInstructionsSection';

// The section makes its reads through the app's limiter, which the tests skip. See fastReads.ts.
vi.mock('@/api/middleware', async (importOriginal) => {
  const { withFastReads } = await import('@/features/sessions/test/fastReads');
  return withFastReads(await importOriginal());
});

afterEach(async () => {
  await connection.check();
});

const SAVED_AT = new Date(Date.now() - 2 * 3_600_000).toISOString();

function renderSection() {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } }
  });
  return render(
    <QueryClientProvider client={queryClient}>
      <OwnerInstructionsSection />
    </QueryClientProvider>
  );
}

function controls() {
  const section = screen.getByTestId('owner-instructions');
  return {
    section,
    text: within(section).getByRole('textbox', { name: 'Instructions for every agent' }),
    save: within(section).getByRole('button', { name: /Save|Saving…/ })
  };
}

describe('owner instructions section', () => {
  it('says when there are none, and what they are for', async () => {
    server.use(...ownerInstructionsHandlers());
    renderSection();
    expect(await screen.findByText('No instructions yet.')).toBeInTheDocument();
    expect(screen.getByRole('heading', { name: 'Instructions', level: 2 })).toBeInTheDocument();
    expect(screen.getByText(/A project's own instructions come after them/)).toBeInTheDocument();
    expect(controls().text).toHaveValue('');
    expect(controls().save).toBeDisabled();
    expect(screen.getByText('0 of 8,192 bytes')).toBeInTheDocument();
  });

  it('saves the first version, trimmed, and drops the draft', async () => {
    server.use(...ownerInstructionsHandlers());
    const user = userEvent.setup();
    renderSection();
    await screen.findByText('No instructions yet.');

    await user.type(controls().text, '  Write plainly.\n');
    expect(controls().save).toBeEnabled();
    await user.click(controls().save);

    expect(await screen.findByText(/^Version 1, saved /)).toBeInTheDocument();
    expect(controls().text).toHaveValue('Write plainly.');
    expect(controls().save).toBeDisabled();
    expect(screen.queryByRole('button', { name: 'Discard draft' })).not.toBeInTheDocument();
  });

  it('keeps the draft on a 409 and offers to save over the current version', async () => {
    server.use(...ownerInstructionsHandlers({ version: 1, text: 'Old.', updated_at: SAVED_AT }));
    const user = userEvent.setup();
    renderSection();
    await screen.findByText('Version 1, saved 2h ago.');

    await user.clear(controls().text);
    await user.type(controls().text, 'Mine.');
    // Another tab saves version 2 while this draft is open.
    const other = await fetch(`${API_URL}/owner/instructions`, {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ text: 'Theirs.', expected_version: 1 })
    });
    expect(other.status).toBe(200);
    await user.click(controls().save);

    const conflict = await screen.findByTestId('owner-instructions-conflict');
    expect(conflict).toHaveTextContent('changed to version 2 while you were editing');
    expect(within(conflict).getByText('Theirs.')).toBeInTheDocument();
    expect(controls().text).toHaveValue('Mine.');
    expect(
      screen.queryByText('Owner instructions changed since they were read')
    ).not.toBeInTheDocument();

    await user.click(screen.getByRole('button', { name: 'Save over version 2' }));
    expect(await screen.findByText(/^Version 3/)).toBeInTheDocument();
    expect(controls().text).toHaveValue('Mine.');
    expect(screen.queryByTestId('owner-instructions-conflict')).not.toBeInTheDocument();
  });

  it('counts UTF-8 bytes and refuses a draft over the bound', async () => {
    server.use(...ownerInstructionsHandlers());
    const user = userEvent.setup();
    renderSection();
    await screen.findByText('No instructions yet.');

    await user.click(controls().text);
    await user.paste('é'.repeat(4096));
    expect(screen.getByText('8,192 of 8,192 bytes')).toBeInTheDocument();
    expect(controls().save).toBeEnabled();

    await user.type(controls().text, 'x');
    expect(screen.getByText('8,193 of 8,192 bytes (1 over)')).toBeInTheDocument();
    expect(controls().save).toBeDisabled();

    await user.click(screen.getByRole('button', { name: 'Discard draft' }));
    expect(controls().text).toHaveValue('');
  });
});
