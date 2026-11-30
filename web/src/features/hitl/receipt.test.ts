import { describe, expect, it } from 'vitest';
import type { HITLView } from '@/lib/contract';
import { approvalRequest, decisionReceipt, hitlView } from '@/test/fixtures/hitl';
import { decidedLine, isDecided, toolLabel } from './receipt';

const NOW = Date.parse('2026-11-29T12:00:00Z');
const DAYS_AGO_2 = '2026-11-27T11:00:00Z';

function decided(
  approvals: { id: string; approved: boolean }[],
  overrides: Partial<HITLView> = {}
): HITLView {
  const base = hitlView('r1', {
    request: {
      ...hitlView('r1').request,
      payload: approvalRequest({
        tools: [
          {
            id: 'a',
            call_id: 'toolu_1',
            name: 'mcp__home-tools-approval__secure_control',
            args: { entity: 'lock.front_door' }
          },
          { id: 'b', call_id: 'toolu_2', name: 'Bash', args: {} }
        ]
      })
    }
  });
  const receipt = decisionReceipt(base.request);
  return {
    ...base,
    response: {
      ...receipt,
      response: {
        type: 'tool_approval_response',
        approvals: approvals.map((a) => ({ ...a, rejection_reason: null })),
        reviewed_context: {}
      }
    },
    transport_state: 'accepted',
    decided_at: DAYS_AGO_2,
    ...overrides
  };
}

describe('isDecided', () => {
  it('is true once the decision reached the runtime, or the request was answered or expired', () => {
    expect(isDecided(decided([{ id: 'a', approved: false }]))).toBe(true);
    const base = hitlView('r2');
    expect(isDecided({ ...base, request: { ...base.request, availability: 'answered' } })).toBe(
      true
    );
    expect(isDecided({ ...base, request: { ...base.request, availability: 'unavailable' } })).toBe(
      true
    );
  });

  it('is false while a request waits, and while its decision is still on its way', () => {
    expect(isDecided(hitlView('r3'))).toBe(false);
    for (const state of ['recorded', 'sending', 'uncertain']) {
      expect(isDecided(decided([{ id: 'a', approved: true }], { transport_state: state }))).toBe(
        false
      );
    }
    const stale = hitlView('r4');
    expect(isDecided({ ...stale, request: { ...stale.request, availability: 'stale' } })).toBe(
      false
    );
  });
});

describe('decidedLine', () => {
  it('names the rejected tool without its call id, and how long ago', () => {
    expect(decidedLine(decided([{ id: 'a', approved: false }]), NOW)).toBe(
      'Rejected: home-tools-approval secure_control · 2d ago'
    );
  });

  it('groups approvals and rejections', () => {
    expect(
      decidedLine(
        decided([
          { id: 'a', approved: false },
          { id: 'b', approved: true }
        ]),
        NOW
      )
    ).toBe('Approved: Bash; Rejected: home-tools-approval secure_control · 2d ago');
  });

  it('says what happened to a request nobody answered here', () => {
    const base = hitlView('r5', { requested_at: DAYS_AGO_2 });
    expect(
      decidedLine({ ...base, request: { ...base.request, availability: 'unavailable' } }, NOW)
    ).toBe('Expired: tool.a, tool.b · 2d ago');
    expect(
      decidedLine({ ...base, request: { ...base.request, availability: 'answered' } }, NOW)
    ).toBe('Answered elsewhere: tool.a, tool.b · 2d ago');
  });

  it('drops the age when the server sent no time', () => {
    expect(decidedLine(decided([{ id: 'a', approved: true }], { decided_at: null }), NOW)).toBe(
      'Approved: home-tools-approval secure_control'
    );
  });
});

describe('toolLabel', () => {
  it('reads an MCP tool as its server and name', () => {
    expect(toolLabel('mcp__home-tools-approval__secure_control')).toBe(
      'home-tools-approval secure_control'
    );
    expect(toolLabel('Bash')).toBe('Bash');
  });
});
