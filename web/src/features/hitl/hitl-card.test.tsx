import { screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { http, HttpResponse } from 'msw';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { API_URL } from '@/api/config';
import { keys } from '@/api';
import { approvalRequest, decisionReceipt, hitlView, mergeSummary } from '@/test/fixtures/hitl';
import { projection, view as taskView } from '@/test/fixtures/tasks';
import { server } from '@/test/msw/server';
import { createFakeHITL } from './handlers';
import { HITLCard } from './hitl-card';
import { renderRouted } from './test-utils';

// Rendering through the real router's context and the round trips below can be slow under a full,
// parallel test run; give the slowest test here more than the default budget.
vi.setConfig({ testTimeout: 15000 });

let n = 0;
let id: string;
let fake: ReturnType<typeof createFakeHITL>;

beforeEach(() => {
  id = `card-${++n}`;
  fake = createFakeHITL({
    [id]: hitlView(id, { context: { project_id: 'p1', session_id: 's1', title: 'Fix login' } })
  });
  server.use(...fake.handlers);
});

describe('HITLCard', () => {
  it('renders the server merge context as text and loads details only when opened', async () => {
    server.use(http.get(`${API_URL}/tasks`, () => HttpResponse.json([])));
    const base = hitlView(id);
    fake.views.set(id, {
      ...base,
      request: {
        ...base.request,
        payload: approvalRequest({
          tools: [
            {
              id: 'a',
              call_id: 'call',
              name: 'mainloop.merge_pull_request_with_approval',
              args: { proposal_id: 'proposal-1', request_id: 'merge-1' }
            }
          ]
        })
      },
      merge: [
        {
          tool_id: 'a',
          proposal_id: 'proposal-1',
          availability: 'ready',
          summary_digest: 'a'.repeat(64),
          summary: mergeSummary({
            title: '<img src=x onerror=alert(1)>',
            description_excerpt: '<script>run()</script>',
            head: 'feature/retry'
          }),
          repository: 'owner/repo',
          pr_number: 7,
          head: 'feature/retry',
          head_sha: 'b'.repeat(40),
          base: 'main',
          base_sha: 'c'.repeat(40),
          pr_url: 'https://github.com/owner/repo/pull/7',
          compare_url: 'https://github.com/owner/repo/compare/main...feature%2Fretry',
          protected_matches: [],
          stale: false,
          state: 'prepared',
          deadline: null,
          freshness_reason: null,
          details_url: null
        }
      ]
    });
    const details: string[] = [];
    server.use(
      http.get(`${API_URL}/hitl/${id}/merge/proposal-1/details`, ({ request }) => {
        details.push(request.url);
        return HttpResponse.json({
          request_id: id,
          proposal_id: 'proposal-1',
          section: 'files',
          cursor: 0,
          next_cursor: null,
          truncated: false,
          summary_digest: 'a'.repeat(64),
          items: [{ filename: 'src/retry.ts' }]
        });
      })
    );
    const user = userEvent.setup();
    const { container } = renderRouted(<HITLCard requestId={id} />);
    expect(
      await screen.findByRole('heading', { name: '<img src=x onerror=alert(1)>' })
    ).toBeInTheDocument();
    expect(container.querySelector('img, script')).toBeNull();
    expect(container).toHaveTextContent('<script>run()</script>');
    expect(container).toHaveTextContent('owner/repo #7');
    expect(container).toHaveTextContent('Head: feature/retry');
    expect(screen.getByTitle('b'.repeat(40))).toHaveTextContent('bbbbbbb');
    expect(container).toHaveTextContent('Base: main');
    expect(container).toHaveTextContent('Proposal proposal-1');
    expect(container).toHaveTextContent('Merge state: prepared');
    expect(screen.getByRole('link', { name: 'Open PR' })).toHaveAttribute(
      'href',
      'https://github.com/owner/repo/pull/7'
    );
    expect(screen.getByRole('link', { name: 'Compare diff' })).toHaveAttribute(
      'href',
      'https://github.com/owner/repo/compare/main...feature%2Fretry'
    );
    expect(details).toHaveLength(0);
    await user.click(screen.getByText('Changed paths'));
    expect(await screen.findByText('src/retry.ts')).toBeInTheDocument();
    expect(details).toHaveLength(1);
  });

  it('loads the request, mirrors it into the query cache and links the owning task', async () => {
    server.use(
      http.get(`${API_URL}/tasks`, () =>
        HttpResponse.json([
          taskView(
            { id: 'task-1', title: 'Add retry button' },
            { projection: projection({ pending_approval_ids: [id] }) }
          )
        ])
      )
    );
    const { queryClient } = renderRouted(<HITLCard requestId={id} />);
    expect(screen.getByText('Loading session input…')).toBeInTheDocument();
    expect(await screen.findByRole('heading', { name: 'Session needs input' })).toBeInTheDocument();
    const link = await screen.findByTestId('hitl-task-link');
    expect(link).toHaveTextContent('Add retry button');
    expect(screen.getByRole('link', { name: 'Add retry button' })).toHaveAttribute(
      'href',
      '/tasks/task-1'
    );
    expect(queryClient.getQueryData(keys.hitl(id))).toMatchObject({ request: { id } });
  });

  it('shows no task link when no task is waiting on this request', async () => {
    server.use(http.get(`${API_URL}/tasks`, () => HttpResponse.json([])));
    renderRouted(<HITLCard requestId={id} />);
    await screen.findByRole('heading', { name: 'Session needs input' });
    await waitFor(() => expect(screen.queryByTestId('hitl-task-link')).not.toBeInTheDocument());
  });

  it('records one decision end to end and shows the receipt', async () => {
    server.use(http.get(`${API_URL}/tasks`, () => HttpResponse.json([])));
    const user = userEvent.setup();
    renderRouted(<HITLCard requestId={id} />);
    await screen.findByRole('heading', { name: 'Session needs input' });
    await user.click(await screen.findByRole('button', { name: /^Approve tool\.a/ }));
    await user.click(screen.getByRole('button', { name: /^Reject tool\.b/ }));
    await user.type(screen.getByLabelText(/Rejection reason/), 'Keep tests');
    const send = screen.getByRole('button', { name: 'Send response' });
    await user.click(send);
    await user.click(send);
    expect(await screen.findByText('Your recorded response')).toBeInTheDocument();
    expect(fake.calls).toHaveLength(1);
    expect(fake.calls[0]?.response).toMatchObject({
      approvals: [
        { id: 'a', approved: true },
        { id: 'b', approved: false, rejection_reason: 'Keep tests' }
      ]
    });
    expect(screen.getByRole('status')).toHaveTextContent('Decision recorded');
  });

  it('two cards for one request share one submit', async () => {
    server.use(http.get(`${API_URL}/tasks`, () => HttpResponse.json([])));
    const user = userEvent.setup();
    renderRouted(
      <>
        <HITLCard requestId={id} />
        <HITLCard requestId={id} />
      </>
    );
    await screen.findAllByRole('heading', { name: 'Session needs input' });
    const [first] = await screen.findAllByRole('button', { name: /^Approve tool\.a/ });
    await user.click(first!);
    await user.click(screen.getAllByRole('button', { name: /^Reject tool\.b/ })[0]!);
    await user.click(screen.getAllByRole('button', { name: 'Send response' })[0]!);
    await waitFor(() => expect(screen.getAllByText('Your recorded response')).toHaveLength(2));
    expect(fake.calls).toHaveLength(1);
  });

  it('a 404 on the first read offers a refresh instead of hanging', async () => {
    server.use(http.get(`${API_URL}/tasks`, () => HttpResponse.json([])));
    renderRouted(<HITLCard requestId="missing" />);
    expect(await screen.findByRole('alert')).toHaveTextContent('Could not refresh this request');
    expect(screen.getByRole('button', { name: 'Refresh status' })).toBeEnabled();
  });

  it('shows the owner-write gate as a disabled state', async () => {
    server.use(http.get(`${API_URL}/tasks`, () => HttpResponse.json([])));
    fake.views.set(id, hitlView(id, { writes_enabled: false }));
    renderRouted(<HITLCard requestId={id} />);
    expect(await screen.findByText('Responding disabled by the server.')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Send response' })).toBeDisabled();
  });

  it('keeps a receipt in place after Send, naming each decision, and focuses it', async () => {
    server.use(http.get(`${API_URL}/tasks`, () => HttpResponse.json([])));
    const user = userEvent.setup();
    renderRouted(<HITLCard requestId={id} />);
    await screen.findByRole('heading', { name: 'Session needs input' });
    await user.click(await screen.findByRole('button', { name: /^Approve tool\.a/ }));
    await user.click(screen.getByRole('button', { name: /^Reject tool\.b/ }));
    await user.click(screen.getByRole('button', { name: 'Send response' }));
    const receipt = await screen.findByTestId('hitl-receipt');
    expect(receipt).toHaveTextContent(/^Approved tool\.a, rejected tool\.b · \S/);
    await waitFor(() => expect(receipt).toHaveFocus());
    expect(document.activeElement).not.toBe(document.body);
  });

  it('keeps focus on the request heading when the send is uncertain, never on the body', async () => {
    server.use(http.get(`${API_URL}/tasks`, () => HttpResponse.json([])));
    fake.setRespondMode({ status: 500, detail: 'Server error' });
    const user = userEvent.setup();
    renderRouted(<HITLCard requestId={id} />);
    await screen.findByRole('heading', { name: 'Session needs input' });
    await user.click(await screen.findByRole('button', { name: /^Approve tool\.a/ }));
    await user.click(screen.getByRole('button', { name: /^Reject tool\.b/ }));
    await user.click(screen.getByRole('button', { name: 'Send response' }));
    // Longer than the default: several renders and a round trip precede this under a full run.
    expect(
      await screen.findByText('Decision delivery uncertain', {}, { timeout: 5000 })
    ).toBeInTheDocument();
    expect(screen.getByRole('heading', { name: 'Session needs input' })).toHaveFocus();
    expect(document.activeElement).not.toBe(document.body);
  });

  it('shows a request already decided as one closed line, and opens it on a tap', async () => {
    server.use(http.get(`${API_URL}/tasks`, () => HttpResponse.json([])));
    const base = hitlView(id, { context: { session_id: 's1', title: 'Main thread' } });
    fake.views.set(id, {
      ...base,
      response: decisionReceipt(base.request),
      transport_state: 'accepted',
      decided_at: '2026-01-01T00:00:00Z'
    });
    const user = userEvent.setup();
    renderRouted(<HITLCard requestId={id} />);
    const line = await screen.findByRole('button', {
      name: /^Approved: tool\.a; Rejected: tool\.b · /
    });
    expect(line).toHaveAttribute('aria-expanded', 'false');
    expect(screen.queryByRole('heading', { name: 'Session needs input' })).toBeNull();
    expect(screen.queryByText('Decision delivered')).toBeNull();
    await user.click(line);
    expect(line).toHaveAttribute('aria-expanded', 'true');
    expect(screen.getByRole('heading', { name: 'Session needs input' })).toBeInTheDocument();
    expect(screen.getByText('Decision delivered')).toBeInTheDocument();
    await user.click(line);
    expect(screen.queryByRole('heading', { name: 'Session needs input' })).toBeNull();
  });
});
