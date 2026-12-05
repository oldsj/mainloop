/**
 * Component tests ported from the frozen `frontend/src/lib/hitl.test.ts`:
 *   - "shared renderer: read-only states, escaped metadata and provider reasons"
 *   - "renders observer/API-created requests from the isolated PostgreSQL integration"
 * and from `frontend/scripts/hitl-reactivity.mjs` (visiblePolling test 1, approval feedback).
 * The two integration tests read JSON files from the Python backend there; here the same states
 * are built in code, since the Go endpoints are not merged yet.
 */
import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, it, vi } from 'vitest';
import { buildHITLResponse, hitlStatus, reasonNotice, type HITLDraft } from '@/lib/hitl';
import type { HITLView } from '@/lib/contract';
import { approvalRequest, decisionReceipt, hitlView } from '@/test/fixtures/hitl';
import { statusTone } from './evidence';
import { HITLRequest } from './hitl-request';
import { renderRouted, requestProps, snapshotOf } from './test-utils';

const show = (view: HITLView, extra: Parameters<typeof snapshotOf>[0] = {}) =>
  renderRouted(<HITLRequest {...requestProps({ snapshot: snapshotOf({ view, ...extra }) })} />);

function withPayload(payload: unknown, overrides: Partial<HITLView> = {}): HITLView {
  const base = hitlView();
  return { ...base, ...overrides, request: { ...base.request, payload: payload as never } };
}

describe('shared renderer (frozen: shared renderer test)', () => {
  it('names the runtime in the reason notice and escapes agent-supplied args', () => {
    const view = hitlView('request', { context: { provider: 'codex' } });
    const { container } = show(view);
    expect(screen.getByText(/runtime receives rejection only/)).toBeInTheDocument();
    expect(container.querySelector('script')).toBeNull();
    expect(container).toHaveTextContent('<script>');
    expect(reasonNotice(null)).toMatch(/not verified/);
  });

  it('shows an uncertain receipt as read-only, with no way to send again', () => {
    const base = hitlView('request', { context: { provider: 'claude' } });
    const view = {
      ...base,
      response: decisionReceipt(base.request),
      transport_state: 'uncertain' as const
    };
    show(view);
    expect(screen.getByText(/Claude’s denial message/)).toBeInTheDocument();
    expect(screen.getByText('Keep tests')).toBeInTheDocument();
    expect(screen.getByRole('status')).toHaveTextContent('Decision delivery uncertain');
    expect(screen.queryByRole('button', { name: 'Send response' })).not.toBeInTheDocument();
  });

  it('shows a disabled state and disables every field when the server has writes off', () => {
    const { container } = show(hitlView('request', { writes_enabled: false }));
    expect(screen.getByRole('status')).toHaveTextContent('Responding disabled');
    expect(screen.getByText('Responding disabled by the server.')).toBeInTheDocument();
    expect(container.querySelectorAll('fieldset').length).toBeGreaterThan(0);
    for (const group of container.querySelectorAll('fieldset')) expect(group).toBeDisabled();
    expect(screen.getByRole('button', { name: 'Send response' })).toBeDisabled();
  });

  it('refuses a malformed payload and offers no controls', () => {
    show(withPayload({ type: 'bad' }));
    expect(screen.getByRole('alert')).toHaveTextContent('Malformed or unsupported');
    expect(screen.queryByRole('button', { name: 'Send response' })).not.toBeInTheDocument();
  });

  it('words a stale observation as stale', () => {
    expect(
      hitlStatus({ ...hitlView(), request: { ...hitlView().request, availability: 'stale' } })
    ).toMatch(/stale/);
  });

  it('shows a merge call like any other tool call: its arguments, Approve and Reject', async () => {
    const user = userEvent.setup();
    const onRespond = vi.fn();
    const view = withPayload(
      approvalRequest({
        tools: [
          {
            id: 'm',
            call_id: 'native-m',
            name: 'merge_pull_request_with_approval',
            args: { project_id: 'p1', pr_number: 7, expected_sha: 'b'.repeat(40) }
          }
        ]
      })
    );
    renderRouted(<HITLRequest {...requestProps({ snapshot: snapshotOf({ view }), onRespond })} />);
    const call = screen.getByRole('group', { name: 'merge_pull_request_with_approval' });
    expect(within(call).getByText(/"expected_sha": "b{40}"/)).toBeInTheDocument();
    await user.click(
      screen.getByRole('button', {
        name: 'Approve merge_pull_request_with_approval, call native-m'
      })
    );
    await user.click(screen.getByRole('button', { name: 'Send response' }));
    expect(onRespond).toHaveBeenCalledWith({
      decisions: { m: 'approve' },
      reasons: {},
      answers: []
    });
  });
});

describe('observer and API-created requests (frozen: isolated PostgreSQL integration test)', () => {
  const ordinary = approvalRequest({
    tools: [{ id: 'o', call_id: 'native-o', name: 'ordinary.tool', args: {} }]
  });

  it('pending, disabled, stale, unavailable and answered requests', () => {
    const states: [HITLView, RegExp][] = [
      [withPayload(ordinary), /Waiting for your response/],
      [withPayload(ordinary, { writes_enabled: false }), /Responding disabled/],
      [
        {
          ...withPayload(ordinary),
          request: { ...hitlView().request, payload: ordinary, availability: 'stale' }
        },
        /Observation stale/
      ],
      [withPayload(ordinary, { answerable: false }), /Request unavailable/],
      [
        (() => {
          const v = withPayload(ordinary);
          return {
            ...v,
            response: decisionReceipt(v.request),
            transport_state: 'accepted' as const
          };
        })(),
        /Decision delivered/
      ]
    ];
    for (const [view, status] of states) {
      const { unmount } = show(view);
      expect(screen.getByText('ordinary.tool')).toBeInTheDocument();
      expect(screen.getByRole('status')).toHaveTextContent(status);
      unmount();
    }
  });

  it('questions show every choice, a free-text field and escaped future metadata', () => {
    const questions = {
      type: 'ask_user_request',
      id: 'q',
      nested: null,
      questions: [
        { question: 'Which systems?', choices: ['Linux', 'macOS'], multiple: true },
        { question: 'Why?', choices: null, multiple: false }
      ],
      future_metadata: '<script>alert(1)</script>'
    };
    const { container } = show(withPayload(questions));
    expect(screen.getByRole('heading', { name: 'Questions for you' })).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Linux' })).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'macOS' })).toBeInTheDocument();
    expect(screen.getByLabelText('Your answer')).toBeInTheDocument();
    expect(container.querySelector('script')).toBeNull();
    expect(container).toHaveTextContent('future_metadata');
  });

  it('an answered question shows the recorded answers, matching what the form builds', () => {
    const payload = {
      type: 'ask_user_request',
      id: 'q',
      nested: null,
      questions: [
        { question: 'Which systems?', choices: ['Linux', 'macOS'], multiple: true },
        { question: 'Why?', choices: null, multiple: false }
      ]
    };
    const answer = buildHITLResponse(payload, {
      decisions: {},
      reasons: {},
      answers: [['Linux', 'macOS'], ['Keep tests']]
    });
    const base = withPayload(payload);
    show({
      ...base,
      response: { ...decisionReceipt(base.request), response: answer as never },
      transport_state: 'accepted'
    });
    expect(screen.getByText(/Answer 1: Linux, macOS/)).toBeInTheDocument();
    expect(screen.getByText(/Answer 2: Keep tests/)).toBeInTheDocument();
  });

  it('sends the chosen answers, one per question', async () => {
    const user = userEvent.setup();
    const onRespond = vi.fn<(draft: HITLDraft) => void>();
    const payload = {
      type: 'ask_user_request',
      id: 'q',
      nested: null,
      questions: [
        { question: 'Which systems?', choices: ['Linux', 'macOS'], multiple: true },
        { question: 'Why?', choices: null, multiple: false }
      ]
    };
    renderRouted(
      <HITLRequest
        {...requestProps({ snapshot: snapshotOf({ view: withPayload(payload) }), onRespond })}
      />
    );
    const send = screen.getByRole('button', { name: 'Send response' });
    expect(send).toBeDisabled();
    await user.click(screen.getByRole('button', { name: 'Linux' }));
    await user.click(screen.getByRole('button', { name: 'macOS' }));
    expect(screen.getByRole('button', { name: 'Linux' })).toHaveAttribute('aria-pressed', 'true');
    await user.type(screen.getByLabelText('Your answer'), 'Keep tests');
    await user.click(send);
    expect(onRespond).toHaveBeenCalledWith(
      expect.objectContaining({ answers: [['Linux', 'macOS'], ['Keep tests']] })
    );
  });
});

describe('approval feedback (frozen: hitl-reactivity visiblePolling test 1)', () => {
  it('tracks decisions and the rejection reason for ids that look like object keys', async () => {
    const user = userEvent.setup();
    const onRespond = vi.fn<(draft: HITLDraft) => void>();
    const payload = approvalRequest({
      tools: [
        { id: '__proto__', call_id: 'native-proto', name: 'tool.first', args: {} },
        { id: 'second', call_id: 'native-second', name: 'tool.second', args: {} }
      ]
    });
    renderRouted(
      <HITLRequest
        {...requestProps({ snapshot: snapshotOf({ view: withPayload(payload) }), onRespond })}
      />
    );
    const send = screen.getByRole('button', { name: 'Send response' });
    expect(send).toBeDisabled();

    const rejectFirst = screen.getByRole('button', { name: /^Reject tool\.first/ });
    await user.click(rejectFirst);
    expect(rejectFirst).toHaveAttribute('aria-pressed', 'true');
    expect(screen.getByLabelText(/Rejection reason/)).toBeInTheDocument();
    expect(send).toBeDisabled();

    await user.click(screen.getByRole('button', { name: /^Approve tool\.second/ }));
    expect(send).toBeEnabled();

    await user.type(screen.getByLabelText(/Rejection reason/), 'Keep tests');
    await user.click(send);
    const rejected = onRespond.mock.calls[0]![0];
    expect(buildHITLResponse(payload, rejected)).toMatchObject({
      approvals: [
        { id: '__proto__', approved: false, rejection_reason: 'Keep tests' },
        { id: 'second', approved: true }
      ]
    });

    await user.click(screen.getByRole('button', { name: /^Approve tool\.first/ }));
    expect(screen.queryByLabelText(/Rejection reason/)).not.toBeInTheDocument();
    await user.click(send);
    const approved = onRespond.mock.calls[1]![0];
    expect(Object.hasOwn(approved.reasons, '__proto__')).toBe(false);
    const response = buildHITLResponse(payload, approved);
    expect(response.type === 'tool_approval_response' && response.approvals[0]).toEqual({
      id: '__proto__',
      approved: true
    });
  });
});

describe('loading, errors and refresh', () => {
  it('shows a loading line before the first read', () => {
    renderRouted(<HITLRequest {...requestProps({ snapshot: snapshotOf({ view: null }) })} />);
    expect(screen.getByRole('status')).toHaveTextContent('Loading session input…');
  });

  it('offers a refresh when the first read failed', async () => {
    const user = userEvent.setup();
    const onRefresh = vi.fn();
    renderRouted(
      <HITLRequest
        {...requestProps({
          snapshot: snapshotOf({ view: null, error: 'Could not refresh this request.' }),
          onRefresh
        })}
      />
    );
    await user.click(screen.getByRole('button', { name: 'Refresh status' }));
    expect(onRefresh).toHaveBeenCalledTimes(1);
  });

  it('locks every control while the decision is uncertain and says not to submit again', () => {
    const { container } = show(hitlView(), {
      uncertain: true,
      stale: true,
      error: 'Decision delivery uncertain. Checking the recorded result; do not submit again.'
    });
    expect(screen.getByRole('alert')).toHaveTextContent('do not submit again');
    expect(container.querySelectorAll('fieldset').length).toBeGreaterThan(0);
    for (const group of container.querySelectorAll('fieldset')) expect(group).toBeDisabled();
    expect(screen.getByRole('button', { name: 'Send response' })).toBeDisabled();
  });

  it('shows Recording… and blocks a second press while a submit is in flight', () => {
    show(hitlView(), { busy: true });
    expect(screen.getByRole('button', { name: 'Recording…' })).toBeDisabled();
    expect(screen.getByRole('button', { name: 'Refresh status' })).toBeDisabled();
  });

  it('links to the continuation request and the original conversation', () => {
    const view = hitlView('request', {
      route_request_id: 'next',
      context: {
        session_id: 's1',
        role: 'worker',
        title: 'Fix login',
        project_id: 'p1',
        project_name: 'Web'
      }
    });
    show(view);
    expect(screen.getByRole('link', { name: 'Open continuation request' })).toHaveAttribute(
      'href',
      '/?hitl=next'
    );
    expect(screen.getByRole('link', { name: 'Open original conversation' })).toHaveAttribute(
      'href',
      '/sessions/s1'
    );
    expect(screen.getByRole('link', { name: 'Web' })).toHaveAttribute('href', '/projects/p1');
    expect(screen.getByText(/Fix login/)).toBeInTheDocument();
  });
});

describe('follow-up 1: request problems', () => {
  it('a malformed recorded response is a request problem, not a render crash', () => {
    show({ ...hitlView(), response: { response: { type: 'tool_approval_response' } } as never });
    expect(screen.getByText('Request cannot be shown')).toBeInTheDocument();
    expect(screen.getByText(/the recorded approvals are malformed/)).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Send response' })).toBeNull();
  });
});

describe('follow-up 1: copy, links and guards', () => {
  it.each([null, 'something-new'])(
    'a receipt with transport state %s is worded and toned as recorded, not bad',
    (state) => {
      const base = hitlView();
      const view = { ...base, response: decisionReceipt(base.request), transport_state: state };
      show(view);
      expect(screen.getByRole('status')).toHaveTextContent('Decision recorded');
      expect(statusTone(view)).toBe('active');
    }
  );

  it.each(['sending', 'uncertain', 'rejected_transport'])(
    'a receipt in transport state %s keeps the bad tone',
    (state) => {
      const base = hitlView();
      expect(
        statusTone({ ...base, response: decisionReceipt(base.request), transport_state: state })
      ).toBe('bad');
    }
  );

  it('after a clean re-read with no decision, says what to do and keeps the lock', () => {
    const { container } = show(hitlView(), {
      uncertain: true,
      stale: false,
      error: 'Decision delivery uncertain. Checking the recorded result; do not submit again.'
    });
    const alert = screen.getByRole('alert');
    expect(alert).toHaveTextContent('No decision was recorded');
    expect(alert).toHaveTextContent('Reload to answer again.');
    expect(alert.textContent?.match(/No decision was recorded/g)).toHaveLength(1);
    for (const group of container.querySelectorAll('fieldset')) expect(group).toBeDisabled();
    expect(screen.getByRole('button', { name: 'Send response' })).toBeDisabled();
  });

  it.each([
    ['outer', (v: HITLView) => ({ ...v, request: { ...v.request, outer: undefined } })],
    ['payload', (v: HITLView) => ({ ...v, request: { ...v.request, payload: undefined } })],
    ['request', (v: HITLView) => ({ ...v, request: undefined })]
  ])('a view missing %s renders an error state instead of throwing', async (_name, break_) => {
    const user = userEvent.setup();
    const onRefresh = vi.fn();
    renderRouted(
      <HITLRequest
        {...requestProps({
          snapshot: snapshotOf({ view: break_(hitlView()) as unknown as HITLView }),
          onRefresh
        })}
      />
    );
    expect(screen.getByRole('alert')).toHaveTextContent('cannot display');
    expect(screen.queryByRole('button', { name: 'Send response' })).toBeNull();
    await user.click(screen.getByRole('button', { name: 'Refresh status' }));
    expect(onRefresh).toHaveBeenCalledTimes(1);
  });

  it('lets a long ask-user choice wrap instead of scrolling the card sideways', async () => {
    const longChoice = 'Use the existing retry helper and keep the timeout. '.repeat(40);
    const view = withPayload({
      type: 'ask_user_request',
      id: 'q',
      nested: null,
      questions: [{ question: 'How?', choices: [longChoice.trim(), 'Short'], multiple: false }]
    });
    show(view);
    const button = screen.getByRole('button', { name: longChoice.trim() });
    // jsdom has no layout, so assert the classes that allow wrapping at phone width.
    expect(button).toHaveClass('whitespace-normal', 'h-auto', 'max-w-full', 'text-left');
    expect(button.className).not.toMatch(/(^|\s)whitespace-nowrap(\s|$)/);
    await waitFor(() => expect(button).toBeEnabled());
  });
});

describe('decision state (UI-C)', () => {
  it('a selected Reject fills as strongly as a selected Approve, with a check and its label', async () => {
    const user = userEvent.setup();
    show(hitlView());
    const approve = screen.getByRole('button', { name: /^Approve tool\.a/ });
    const reject = screen.getByRole('button', { name: /^Reject tool\.b/ });
    await user.click(reject);
    expect(reject).toHaveTextContent(/^Rejected$/);
    expect(reject.querySelector('svg')).not.toBeNull();
    expect(reject).toHaveClass(
      'aria-pressed:bg-destructive',
      'aria-pressed:text-destructive-foreground'
    );
    expect(approve).toHaveTextContent(/^Approve$/);
    expect(approve.querySelector('svg')).toBeNull();
    await user.click(approve);
    expect(approve).toHaveTextContent(/^Approved$/);
    expect(approve.querySelector('svg')).not.toBeNull();
    // Each tool has its own decision: choosing Approve for one does not clear a Reject on another.
    expect(reject).toHaveTextContent(/^Rejected$/);
    expect(reject.querySelector('svg')).not.toBeNull();
  });
});
