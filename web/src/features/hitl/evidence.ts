/** Pure helpers for the request view and the status line. Nothing here calls the backend. */
import type { HITLView } from '@/lib/contract';
import type { Tone } from '@/lib/taskState';

/** The recorded response must have the shape the receipt reads; anything else is a problem. */
function receiptProblem(receipt: unknown): string | null {
  if (receipt === null || receipt === undefined) return null;
  const response = (receipt as { response?: unknown }).response;
  if (!response || typeof response !== 'object') return 'the recorded response is missing';
  const { type, approvals, answers } = response as {
    type?: unknown;
    approvals?: unknown;
    answers?: unknown;
  };
  if (type === 'tool_approval_response') {
    return Array.isArray(approvals) && approvals.every((a) => !!a && typeof a === 'object')
      ? null
      : 'the recorded approvals are malformed';
  }
  if (type === 'ask_user_response') {
    return Array.isArray(answers) &&
      answers.every(
        (a) => !!a && typeof a === 'object' && Array.isArray((a as { answer?: unknown }).answer)
      )
      ? null
      : 'the recorded answers are malformed';
  }
  return 'the recorded response has an unknown type';
}

/** A view missing what the renderer reads is a contract violation: show an error, never throw. */
export function viewProblem(view: HITLView): string | null {
  const request: unknown = view.request;
  if (!request || typeof request !== 'object') return 'the request is missing';
  const { outer, payload } = request as { outer?: unknown; payload?: unknown };
  if (!outer || typeof outer !== 'object') return 'the request has no session identity';
  if (payload === undefined || payload === null) return 'the request has no payload';
  return receiptProblem(view.response);
}

/** Tone of the status line. The words come from hitlStatus; this only picks the colour. */
export function statusTone(view: HITLView): Tone {
  if (view.response) {
    if (view.transport_state === 'accepted') return 'ok';
    // Only the states hitlStatus words as a problem are `bad`; null or unknown reads "Decision recorded".
    if (view.transport_state === 'recorded') return 'active';
    if (
      view.transport_state === 'sending' ||
      view.transport_state === 'uncertain' ||
      view.transport_state === 'rejected_transport'
    )
      return 'bad';
    return 'active';
  }
  if (view.route_request_id !== view.request.id) return 'muted';
  if (view.request.availability === 'stale') return 'attention';
  if (!view.answerable || !view.writes_enabled) return 'muted';
  return 'attention';
}

/** Display bound for agent-supplied JSON. The server caps a request at 128 KiB. */
export function clipText(text: string, limit = 131072): string {
  return text.length > limit ? `${text.slice(0, limit)}\n… (truncated)` : text;
}
