/**
 * Sanitized HITL fixtures in the shape of the generated contract (`api/schema.gen.ts`). IDs and
 * digests are invented. Each factory returns a complete generated type, so a contract change
 * fails tsc here rather than in a test that happens to read the missing field.
 */
import type { DecisionReceipt, HITLView, ToolApprovalRequest } from '@/lib/contract';

export function approvalRequest(overrides: Partial<ToolApprovalRequest> = {}): ToolApprovalRequest {
  return {
    type: 'tool_approval_request',
    hint: '',
    tools: [
      { id: 'a', call_id: 'native-a', name: 'tool.a', args: { x: '<script>' } },
      { id: 'b', call_id: 'native-b', name: 'tool.b', args: {} }
    ],
    nested: null,
    unknown: { retained: true },
    ...overrides
  };
}

export function hitlView(id = 'request', overrides: Partial<HITLView> = {}): HITLView {
  return {
    request: {
      id,
      owner_id: 'owner',
      outer: {
        gateway: 'gateway',
        endpoint: 'endpoint',
        runtime_session_id: 'session',
        context_id: 'context',
        task_id: 'task',
        status_message_id: 'status-message',
        request_hash: 'hash'
      },
      payload: approvalRequest(),
      leaves: [],
      associations: [],
      availability: 'pending',
      unavailable_reason: null
    },
    response: null,
    transport_state: null,
    route_request_id: id,
    answerable: true,
    unavailable_reason: null,
    context: {},
    writes_enabled: true,
    ...overrides
  };
}

/** The receipt the server keeps once a decision is recorded. Its response is the output form. */
export function decisionReceipt(request: HITLView['request']): DecisionReceipt {
  return {
    action_id: 'action',
    owner_id: request.owner_id,
    request_hash: request.outer.request_hash,
    request: request.payload,
    response: {
      type: 'tool_approval_response',
      approvals: [
        { id: 'a', approved: true, rejection_reason: null },
        { id: 'b', approved: false, rejection_reason: 'Keep tests' }
      ],
      reviewed_context: {}
    },
    outer: request.outer,
    calls: [],
    associations: [],
    outbound_message_id: 'outbound'
  };
}
