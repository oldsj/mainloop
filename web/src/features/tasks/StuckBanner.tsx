import { Link } from '@tanstack/react-router';
import type { StuckState } from '@/lib/taskState';

/**
 * Says a task is stuck: no agent is working on it, whatever its session still reads. It has no
 * spinner and is not the working colour. On the task's own page Retry is in the actions under it;
 * elsewhere `taskId` adds the link that leads there.
 */
export function StuckBanner({ stuck, taskId }: { stuck: StuckState; taskId?: string }) {
  return (
    <section
      aria-labelledby="stuck-heading"
      data-testid="task-stuck"
      className="gap-xs p-md border-status-attention flex flex-col border-l-2"
    >
      <h2
        id="stuck-heading"
        className="text-muted-foreground text-label font-medium tracking-wide uppercase"
      >
        {stuck.label}
      </h2>
      <p className="text-body break-words">{stuck.text}</p>
      {taskId && stuck.retry ? (
        <p className="text-body">
          <Link
            to="/tasks/$id"
            params={{ id: taskId }}
            data-testid="task-stuck-retry"
            className="min-h-control inline-flex items-center underline"
          >
            Open the task to retry
          </Link>
        </p>
      ) : null}
    </section>
  );
}
