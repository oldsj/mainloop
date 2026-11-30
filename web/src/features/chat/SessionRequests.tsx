import { HITLCard } from '@/features/hitl';
import { useSessionRequests } from '@/features/hitl/session-requests';

export interface SessionRequestsProps {
  sessionId: string;
  /** Already shown elsewhere (by `?hitl=`, or in a live permission prompt); not shown twice. */
  skip?: readonly (string | undefined)[];
}

/**
 * The session's open requests, each as a card, so the owner can answer without leaving the thread.
 * An answered card stays here with its receipt until the page reloads (see `useSessionRequests`); one
 * already decided when it appears is a single closed line.
 * The cards sit at the end of the conversation and scroll with it: the thread is the centre's one
 * scroll, so they never get a pane of their own.
 */
export function SessionRequests({ sessionId, skip }: SessionRequestsProps) {
  const { shown, isError } = useSessionRequests(sessionId, skip);
  if (!shown.length && !isError) return null;
  return (
    <div
      data-testid="session-requests-list"
      role="group"
      className="border-border mx-md flex flex-col border"
      aria-label="Session requests"
    >
      {isError ? (
        <p className="text-muted-foreground p-md text-body" role="status">
          Could not refresh session requests. Retrying…
        </p>
      ) : null}
      {shown.map((id) => (
        <HITLCard key={id} requestId={id} />
      ))}
    </div>
  );
}
