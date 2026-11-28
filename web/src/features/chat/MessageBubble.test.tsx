import {
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
  Outlet,
  RouterProvider
} from '@tanstack/react-router';
import { render, screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { http, HttpResponse } from 'msw';
import { describe, expect, it, vi } from 'vitest';
import { API_URL } from '@/api/config';
import { server } from '@/test/msw/server';
import type { DeliveryNotice } from '@/lib/delivery';
import { messageFixture } from './fixtures';
import { MessageBubble, STOPPED_NOTE } from './MessageBubble';

describe('MessageBubble', () => {
  it('labels the author and renders markdown safely', () => {
    render(
      <MessageBubble
        message={messageFixture({
          role: 'assistant',
          content: 'See [docs](https://example.test) and <b>raw</b>'
        })}
        agentKind="claude"
      />
    );
    expect(screen.getByText('claude@main$')).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'docs' })).toHaveAttribute(
      'rel',
      'noopener noreferrer'
    );
    expect(screen.getByText(/<b>raw<\/b>/)).toBeInTheDocument();
  });

  it('shows an assignment collapsed, with its text on demand and no "You" label', async () => {
    render(
      <MessageBubble
        message={messageFixture({ role: 'user', content: 'Build the **parser** brief' })}
        agentKind="claude"
        assignment
      />
    );
    const block = screen.getByTestId('assignment-block');
    expect(block).not.toHaveAttribute('open');
    expect(screen.getByRole('article', { name: /^Assignment from Mainloop/ })).toBeInTheDocument();
    expect(screen.queryByRole('article', { name: /^You/ })).toBeNull();
    await userEvent.click(within(block).getByText(/Assignment from Mainloop/));
    expect(block).toHaveAttribute('open');
    expect(within(block).getByText('parser')).toBeInTheDocument();
  });

  it('keeps a message from the owner labelled "You" when no assignment is given', () => {
    render(<MessageBubble message={messageFixture({ role: 'user', content: 'hi' })} />);
    expect(screen.getByRole('article', { name: /^You/ })).toBeInTheDocument();
    expect(screen.queryByTestId('assignment-block')).toBeNull();
  });

  it('shows a pasted image attached to a sent message', () => {
    render(
      <MessageBubble
        message={messageFixture({
          role: 'user',
          content: 'what is this?',
          images: [{ id: 'img-1', media_type: 'image/png', data: 'AQIDBA==' }]
        })}
      />
    );
    const image = screen.getByTestId('message-image');
    expect(image).toHaveAttribute('src', 'data:image/png;base64,AQIDBA==');
  });

  it('renders no image strip for a message without images', () => {
    render(<MessageBubble message={messageFixture({ role: 'user', content: 'hi' })} />);
    expect(screen.queryByTestId('message-images')).toBeNull();
  });

  it('labels a reply by the provider that wrote it, not the session it is bound to now', () => {
    render(
      <MessageBubble
        message={messageFixture({ role: 'assistant', content: 'done', provider: 'claude' })}
        agentKind="codex"
      />
    );
    expect(screen.getByText('claude@main$')).toBeInTheDocument();
    expect(screen.queryByText('codex@main$')).toBeNull();
  });

  it('labels the prompt with the thread it was written in', () => {
    render(
      <MessageBubble
        message={messageFixture({ role: 'assistant', content: 'done' })}
        agentKind="claude"
        context="Fix sweep connection pinning"
      />
    );
    expect(screen.getByText('claude@Fix sweep connection pinning$')).toBeInTheDocument();
    expect(screen.queryByText('claude@main$')).toBeNull();
  });

  it('strips the stopped note, marks the author and shows the note once', () => {
    render(
      <MessageBubble
        message={messageFixture({
          role: 'assistant',
          content: `Partial answer\n\n${STOPPED_NOTE}`
        })}
      />
    );
    expect(screen.getByText(/· stopped/)).toBeInTheDocument();
    expect(screen.getByTestId('turn-stopped-note')).toHaveTextContent(STOPPED_NOTE);
    expect(screen.getAllByText(STOPPED_NOTE)).toHaveLength(1);
    expect(screen.getByText('Partial answer')).toBeInTheDocument();
  });

  it('does not treat a user message as stopped', () => {
    render(<MessageBubble message={messageFixture({ content: STOPPED_NOTE })} />);
    expect(screen.queryByTestId('turn-stopped-note')).toBeNull();
  });

  it('labels a child report as the task, not the owner', () => {
    render(
      <MessageBubble
        message={messageFixture({
          content:
            '[report from child task 0a1b2c3d-1111-4222-8333-444455556666 attempt 1; completed; unverified claim]\nAll tests pass.'
        })}
      />
    );
    const report = screen.getByTestId('child-report');
    expect(report).toHaveTextContent('child task 0a1b2c3d · completed');
    expect(report).toHaveTextContent('All tests pass.');
    expect(report).not.toHaveTextContent('report from child');
    expect(report).not.toHaveTextContent('user@main$');
  });

  it('shows a blocked report with its owner action, expanded and never as an assignment', () => {
    render(
      <MessageBubble
        assignment
        message={messageFixture({
          content:
            '[report from child task 9f8e7d6c-1111-4222-8333-444455556666 attempt 2; blocked; unverified claim]\nThe schema is ambiguous.\nOwner action needed: decide the schema'
        })}
      />
    );
    const report = screen.getByTestId('child-report');
    expect(report).toHaveTextContent('child task 9f8e7d6c · blocked');
    expect(report).toHaveTextContent('Owner action needed: decide the schema');
    expect(screen.queryByTestId('assignment-block')).toBeNull();
    expect(screen.queryByRole('group')).toBeNull();
  });

  it.each([
    [
      'a child task',
      '[report from child task 0a1b2c3d-1111-4222-8333-444455556666 attempt 1; completed; unverified claim]\nok',
      /^child task 0a1b2c3d · completed, /
    ],
    [
      'a top-level task',
      '[report from task 5e4d3c2b-1111-4222-8333-444455556666 attempt 1; failed; unverified claim]\nno',
      /^task 5e4d3c2b · failed, /
    ]
  ])('names the article of a report from %s by its title and outcome', (_name, content, name) => {
    render(<MessageBubble message={messageFixture({ content })} />);
    expect(screen.getByRole('article', { name })).toBe(screen.getByTestId('child-report'));
  });

  it('does not make an assistant message a child report', () => {
    render(
      <MessageBubble
        message={messageFixture({
          role: 'assistant',
          content:
            '[report from child task 0a1b2c3d-1111-4222-8333-444455556666 attempt 1; completed; unverified claim]\nbody'
        })}
      />
    );
    expect(screen.queryByTestId('child-report')).toBeNull();
  });

  describe('task references', () => {
    function renderMessageAt(path: string, content: string) {
      const root = createRootRoute({ component: Outlet });
      const router = createRouter({
        routeTree: root.addChildren([
          createRoute({
            getParentRoute: () => root,
            path: '/',
            component: () => (
              <MessageBubble message={messageFixture({ role: 'assistant', content })} />
            )
          }),
          createRoute({
            getParentRoute: () => root,
            path: '/tasks/$id',
            component: () => <p>Task page</p>
          })
        ]),
        history: createMemoryHistory({ initialEntries: [path] })
      });
      render(<RouterProvider router={router} />);
    }

    it('renders a task reference as a clickable in-app link and navigates on click', async () => {
      renderMessageAt(
        '/',
        'See [Fix sweep connection pinning](/tasks/158f277e-83bc-4584-9b29-88d217542832)'
      );
      const link = await screen.findByRole('link', { name: 'Fix sweep connection pinning' });
      expect(link).toHaveAttribute('href', '/tasks/158f277e-83bc-4584-9b29-88d217542832');
      await userEvent.click(link);
      expect(screen.getByText('Task page')).toBeInTheDocument();
    });
  });

  describe('delivery notice', () => {
    const failed: DeliveryNotice = {
      state: 'failed',
      label: 'Not sent',
      reason: 'not sent: agent offline',
      retryable: true
    };

    it('shows the label and reason, and retries the message', async () => {
      const onRetry = vi.fn();
      const message = messageFixture();
      render(<MessageBubble message={message} notice={failed} onRetry={onRetry} />);
      const notice = screen.getByTestId('delivery-notice');
      expect(within(notice).getByTestId('delivery-notice-label')).toHaveTextContent('Not sent');
      expect(within(notice).getByTestId('delivery-notice-reason')).toHaveTextContent(
        'not sent: agent offline'
      );
      await userEvent.click(screen.getByTestId('delivery-retry'));
      expect(onRetry).toHaveBeenCalledWith(message);
    });

    it('disables Retry while retrying is not allowed', () => {
      render(
        <MessageBubble message={messageFixture()} notice={failed} onRetry={vi.fn()} retryDisabled />
      );
      expect(screen.getByTestId('delivery-retry')).toBeDisabled();
    });

    it('offers no Retry for an unconfirmed delivery and says it was not replayed', () => {
      render(
        <MessageBubble
          message={messageFixture()}
          notice={{
            state: 'uncertain',
            label: 'Delivery unconfirmed',
            reason: 'timeout',
            retryable: false
          }}
          onRetry={vi.fn()}
        />
      );
      expect(screen.queryByTestId('delivery-retry')).toBeNull();
      expect(screen.getByTestId('delivery-notice')).toHaveTextContent(
        'Not replayed. Check for a reply before sending again.'
      );
    });

    it('shows no Retry without a handler', () => {
      render(<MessageBubble message={messageFixture()} notice={failed} />);
      expect(screen.queryByTestId('delivery-retry')).toBeNull();
    });

    it('marks a queued message as pending, distinct from a sent one, with no Retry', () => {
      const { rerender } = render(
        <MessageBubble
          message={messageFixture({ content: 'one more thing' })}
          notice={{ state: 'queued', label: 'Queued', reason: null, retryable: false }}
          onRetry={vi.fn()}
        />
      );
      const notice = screen.getByTestId('delivery-notice');
      expect(within(notice).getByTestId('delivery-notice-label')).toHaveTextContent('Queued');
      expect(screen.queryByTestId('delivery-retry')).toBeNull();
      const queuedArticle = screen.getByRole('article', { name: /, queued$/ });
      expect(queuedArticle).toHaveAttribute('data-queued', 'true');
      // Set apart by a dashed edge and muted text, never by fading the block: that fails contrast.
      expect(queuedArticle).toHaveClass('border-dashed');
      expect(queuedArticle.className).not.toMatch(/opacity/);

      // Once promoted, the server stops reporting a queued delivery; the bubble must read as a
      // normal sent message again, not stay dimmed from stale client state.
      rerender(<MessageBubble message={messageFixture({ content: 'one more thing' })} />);
      expect(screen.queryByTestId('delivery-notice')).toBeNull();
      expect(screen.getByRole('article', { name: /^You/ })).not.toHaveAttribute('data-queued');
    });

    it('shows the reason as text, never as markup', () => {
      render(
        <MessageBubble
          message={messageFixture()}
          notice={{ ...failed, reason: '<img src=x onerror=alert(1)>' }}
        />
      );
      expect(screen.getByTestId('delivery-notice-reason')).toHaveTextContent('<img');
      expect(screen.getByTestId('delivery-notice').querySelector('img')).toBeNull();
    });
  });
});

describe('MessageBubble files', () => {
  const shared = (overrides = {}) =>
    messageFixture({
      id: 'm9',
      conversation_id: 's1',
      role: 'assistant',
      content: 'Shared a file.',
      files: [
        {
          id: 'f1',
          name: 'sales.csv',
          media_type: 'text/csv',
          size_bytes: 31,
          direction: 'to_owner'
        }
      ],
      ...overrides
    });

  it('shows a shared file with its name and size, and downloads it from its session', async () => {
    let saved = '';
    server.use(
      http.get(`${API_URL}/sessions/s1/files/f1`, () =>
        HttpResponse.json({
          id: 'f1',
          name: 'sales.csv',
          media_type: 'text/csv',
          size_bytes: 31,
          data: btoa('item,units\nrye,25\n')
        })
      )
    );
    URL.createObjectURL = () => 'blob:fictional';
    URL.revokeObjectURL = () => undefined;
    const click = HTMLAnchorElement.prototype.click;
    HTMLAnchorElement.prototype.click = function (this: HTMLAnchorElement) {
      saved = this.download;
    };
    try {
      render(<MessageBubble message={shared()} agentKind="claude" />);
      await userEvent.click(screen.getByRole('button', { name: 'Download sales.csv · 31 B' }));
      await vi.waitFor(() => expect(saved).toBe('sales.csv'));
    } finally {
      HTMLAnchorElement.prototype.click = click;
    }
  });

  it('says so when a download fails', async () => {
    server.use(
      http.get(`${API_URL}/sessions/s1/files/f1`, () =>
        HttpResponse.json({ detail: 'File not found' }, { status: 404 })
      )
    );
    render(<MessageBubble message={shared()} agentKind="claude" />);
    await userEvent.click(screen.getByTestId('message-file'));
    expect(await screen.findByTestId('message-file-error')).toHaveTextContent(
      'Could not download sales.csv'
    );
  });

  it('shows a file just attached as a plain chip, with nothing to download yet', () => {
    render(
      <MessageBubble
        message={shared({
          role: 'user',
          files: [
            {
              id: 'pending-file-0',
              name: 'menu.pdf',
              media_type: 'application/pdf',
              size_bytes: 2048,
              direction: 'to_agent'
            }
          ]
        })}
      />
    );
    expect(screen.getByTestId('message-file')).toHaveTextContent('menu.pdf · 2 KB');
    expect(screen.queryByRole('button', { name: /Download/ })).not.toBeInTheDocument();
  });
});
