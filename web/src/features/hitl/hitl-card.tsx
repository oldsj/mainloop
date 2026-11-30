import { Link } from '@tanstack/react-router';
import { useId, useState } from 'react';
import { $api } from '@/api';
import { statusLabel, taskForApproval } from '@/lib/taskState';
import { loadMergeDetails, respondHITL, useAnswered, useHITL, hitlClient } from './hitl-client';
import { HITLRequest } from './hitl-request';
import { decidedLine, isDecided } from './receipt';

export interface HITLCardProps {
  /** The approval or question request to show. The card reads its owning task from the cache. */
  requestId: string;
}

/**
 * One request from the inbox, a conversation or the health page. All mounts of one request id
 * share one state machine, so a submit in one place locks the others.
 *
 * A request that was already decided when the card appeared is history: it shows one quiet line,
 * closed, and opens to the full card on a tap. A request the owner could still act on when the card
 * mounted stays whole after it is decided, so its receipt is the feedback for the answer.
 */
export function HITLCard({ requestId }: HITLCardProps) {
  const snapshot = useHITL(requestId);
  const answered = useAnswered().get(requestId);
  const projectId = snapshot.view?.context?.project_id ?? null;
  const tasks = $api.useQuery(
    'get',
    '/tasks',
    { params: { query: { project_id: projectId } } },
    { enabled: !!projectId }
  );
  const task = tasks.data ? taskForApproval(tasks.data, requestId) : null;

  const card = (
    <div className="gap-sm grid">
      {task ? (
        <p data-testid="hitl-task-link" className="px-md text-body">
          <Link
            to="/tasks/$id"
            params={{ id: task.task.id }}
            className="text-primary min-h-control inline-flex items-center underline underline-offset-4"
          >
            {task.task.title}
          </Link>{' '}
          · {statusLabel(task.task.status)}
        </p>
      ) : null}
      <HITLRequest
        key={requestId}
        snapshot={snapshot}
        answeredAt={answered?.answeredAt ?? null}
        onRespond={(draft) =>
          void respondHITL(requestId, draft, snapshot.view?.context?.session_id ?? null)
        }
        onRefresh={() => void hitlClient.refresh(requestId)}
        onLoadMergeDetails={(proposalId, section, cursor) =>
          loadMergeDetails(requestId, proposalId, section, cursor)
        }
      />
    </div>
  );

  const decided = !!snapshot.view && isDecided(snapshot.view);
  // Whether this mount ever saw the request undecided, set while rendering so it never flickers.
  const [seenOpen, setSeenOpen] = useState(false);
  if (snapshot.view && !decided && !seenOpen) setSeenOpen(true);
  const [expanded, setExpanded] = useState(false);
  const body = useId();
  if (!snapshot.view || !decided || seenOpen) return card;
  return (
    <div data-testid="hitl-decided" className="min-w-0">
      <button
        type="button"
        aria-expanded={expanded}
        aria-controls={body}
        onClick={() => setExpanded(!expanded)}
        className="text-muted-foreground min-h-control px-md text-caption flex w-full min-w-0 gap-[1ch] text-left"
      >
        <span aria-hidden="true" className="flex-none">
          {expanded ? '▾' : '▸'}
        </span>
        <span className="min-w-0 truncate">{decidedLine(snapshot.view)}</span>
      </button>
      <div id={body}>{expanded ? card : null}</div>
    </div>
  );
}
