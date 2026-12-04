import { Link } from '@tanstack/react-router';
import { LoaderCircle } from 'lucide-react';
import { StatusBadge } from '@/components/shared/status-badge';
import { agentLabel } from '@/lib/agentLabel';
import type { StuckState } from '@/lib/taskState';
import { statusLabel } from '@/lib/sessionStatus';
import {
  nativeProviderFor,
  relativeTime,
  sessionTone,
  type ProviderFields,
  type SessionRowFields,
  type WorkspaceBadgeFields
} from './model';
import { WorkspaceLifecycleBadge } from './WorkspaceBadges';

// Text on the `bg-accent` fill of the open row (`aria-current`) and of a hovered row. Muted and
// status colours give way to accent-foreground there, so every word on the fill stays at 4.5:1.
// A badge's tone border is dropped on the fill too, so no tone colour is drawn on it.
const ON_FILL =
  'group-hover:text-accent-foreground group-aria-[current=page]:text-accent-foreground group-hover:border-transparent group-aria-[current=page]:border-transparent';

export interface SessionRowProps {
  session: SessionRowFields;
  workspace?: WorkspaceBadgeFields;
  providers: ProviderFields[];
  /** The title of the task this session belongs to. Shown in place of the session title. */
  taskTitle?: string;
  /** The task is stuck: nothing is working on it, whatever the session reads. No spinner then. */
  stuck?: StuckState | null;
}

/**
 * One session in the list. The whole row is the link to its page; the router marks it
 * `aria-current` while open. The `tab` search param is cleared so that a tap in the compact shell
 * opens the page rather than leaving the sessions tab showing.
 */
export function SessionRow({ session, workspace, providers, taskTitle, stuck }: SessionRowProps) {
  const running = session.status === 'active' && !stuck;
  const kind = agentLabel(
    nativeProviderFor(workspace?.manifest.agent_kind ?? session.agent_kind, providers)
  );
  const repo = session.repo_url?.replace('https://github.com/', '');
  // A task's sessions are all named after the repository, so the task's title tells them apart.
  const name = taskTitle || session.title;

  return (
    <Link
      to="/sessions/$id"
      params={{ id: session.id }}
      // Another session opens on its conversation, not at the open transcript's place.
      search={(prev) => ({ ...prev, tab: undefined, transcript: undefined, entry: undefined })}
      className="group gap-xs border-border bg-background text-foreground hover:bg-accent hover:text-accent-foreground aria-[current=page]:bg-accent aria-[current=page]:text-accent-foreground p-md min-h-control flex flex-col border"
    >
      <div className="gap-sm flex items-center justify-between">
        <div className="gap-sm flex min-w-0 items-center">
          {/* The open row's marker. It stays transparent on other rows, so the titles line up. */}
          <span
            aria-hidden="true"
            className="group-aria-[current=page]:text-accent-foreground text-transparent"
          >
            ▌
          </span>
          {running ? (
            <LoaderCircle
              className={`text-status-working size-3 shrink-0 animate-spin ${ON_FILL}`}
              aria-hidden="true"
            />
          ) : null}
          <h3 className="text-body truncate font-medium group-aria-[current=page]:font-semibold">
            {session.parent_session_id ? <span data-testid="child-marker">↳ </span> : null}
            {name}
          </h3>
          {session.topic ? (
            <span
              data-testid="session-topic"
              className={`text-muted-foreground text-caption shrink-0 ${ON_FILL}`}
            >
              #{session.topic}
            </span>
          ) : null}
        </div>
        <time
          dateTime={session.created_at}
          className={`text-muted-foreground text-caption shrink-0 ${ON_FILL}`}
        >
          {relativeTime(session.created_at)}
        </time>
      </div>

      <div className="gap-sm flex flex-wrap items-center justify-between">
        <div className="gap-sm flex min-w-0 flex-wrap items-center">
          <StatusBadge
            label={
              stuck ? stuck.label.toUpperCase() : statusLabel(session.status, session.needs_owner)
            }
            tone={stuck ? 'attention' : sessionTone(session)}
            className={ON_FILL}
          />
          <span
            data-testid="session-kind"
            className={`text-muted-foreground text-caption ${ON_FILL}`}
          >
            {kind}
          </span>
          {workspace ? <WorkspaceLifecycleBadge workspace={workspace} className={ON_FILL} /> : null}
        </div>
        {repo ? (
          <span className={`text-muted-foreground text-caption truncate ${ON_FILL}`}>{repo}</span>
        ) : null}
      </div>

      {session.error ? (
        <div
          className={`text-destructive text-caption truncate ${ON_FILL}`}
        >{`Error: ${session.error}`}</div>
      ) : null}
    </Link>
  );
}
