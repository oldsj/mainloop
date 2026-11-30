import { parseHITL, requestTools } from '@/lib/hitl';
import type { HITLView } from '@/lib/contract';
import { ageAgo, messageTime } from '@/lib/time';

/**
 * The one-line receipt of a recorded response, such as "Approved Bash, rejected Edit · 6:20 PM".
 * Tool names come from the request, so the owner reads names, not call ids. The time is when this
 * browser sent the response; the server's receipt carries none. Empty when nothing was recorded.
 */
export function receiptLine(view: HITLView, answeredAt: string | null): string {
  const response = view.response?.response;
  if (!response) return '';
  const payload = parseHITL(view.request.payload);
  const names = new Map(
    payload?.type === 'tool_approval_request'
      ? requestTools(payload).map((tool) => [tool.id, tool.name])
      : []
  );
  const summary =
    response.type === 'tool_approval_response'
      ? response.approvals
          .map((a) => `${a.approved ? 'approved' : 'rejected'} ${names.get(a.id) ?? a.id}`)
          .join(', ')
      : `answered ${response.answers.length} ${response.answers.length === 1 ? 'question' : 'questions'}`;
  const headline = summary
    ? summary.charAt(0).toUpperCase() + summary.slice(1)
    : 'Response recorded';
  const time = answeredAt ? messageTime(answeredAt) : '';
  return time ? `${headline} · ${time}` : headline;
}

/**
 * A request nobody has to act on: its decision reached the runtime, or it was answered elsewhere or
 * is gone. A decision still on its way (recorded, sending, uncertain) is not settled, so it is not
 * decided: the owner may still need to look at it.
 */
export function isDecided(view: HITLView): boolean {
  const availability = view.request.availability;
  if (availability === 'answered' || availability === 'unavailable') return true;
  return !!view.response && view.transport_state === 'accepted';
}

/** `mcp__home-tools-approval__secure_control` reads "home-tools-approval secure_control". */
export function toolLabel(name: string): string {
  const parts = /^mcp__(.+?)__(.+)$/.exec(name);
  return parts ? `${parts[1]} ${parts[2]}` : name;
}

/**
 * The one quiet line of a decided request, such as "Rejected: home-tools-approval secure_control ·
 * 2d ago". The age is of the decision, or of the request when none was recorded.
 */
export function decidedLine(view: HITLView, now: number = Date.now()): string {
  const payload = parseHITL(view.request.payload);
  const names = new Map(
    payload?.type === 'tool_approval_request'
      ? requestTools(payload).map((tool) => [tool.id, toolLabel(tool.name)])
      : []
  );
  const response = view.response?.response;
  let what: string;
  if (response?.type === 'tool_approval_response') {
    const named = (approved: boolean) =>
      response.approvals
        .filter((a) => a.approved === approved)
        .map((a) => names.get(a.id) ?? a.id)
        .join(', ');
    what = [
      ['Approved', named(true)],
      ['Rejected', named(false)]
    ]
      .filter(([, list]) => list)
      .map(([verb, list]) => `${verb}: ${list}`)
      .join('; ');
  } else if (response) {
    what = `Answered ${response.answers.length} ${response.answers.length === 1 ? 'question' : 'questions'}`;
  } else {
    const tools = [...names.values()].join(', ');
    const verb = view.request.availability === 'unavailable' ? 'Expired' : 'Answered elsewhere';
    what = tools ? `${verb}: ${tools}` : verb;
  }
  what ||= 'Decided';
  const at = view.decided_at ?? view.requested_at;
  const age = at ? ageAgo(at, now) : '';
  return age ? `${what} · ${age}` : what;
}
