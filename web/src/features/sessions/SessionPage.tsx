import { Link, useNavigate } from '@tanstack/react-router';
import { ArrowLeft } from 'lucide-react';
import { useLayoutEffect, useRef, useState, type RefObject } from 'react';
import { ConfirmDialog } from '@/components/shared/confirm-dialog';
import { ErrorRecovery } from '@/components/shared/error-recovery';
import { Skeleton } from '@/components/shared/skeleton';
import { StatusBadge } from '@/components/shared/status-badge';
import { Button } from '@/components/ui/button';
import type { SessionStatus, TaskView } from '@/lib/contract';
import { statusLabel } from '@/lib/sessionStatus';
import { statusLabel as taskStatusLabel, stuckState, taskForSession } from '@/lib/taskState';
import { zoomSession } from '@/lib/zoomSession';
import { useConnection } from '@/shell/ConnectionBanner';
import { PanelBoundary } from '@/shell/PanelBoundary';
import { SessionRequests } from '@/features/chat/SessionRequests';
import { needsOwner } from '@/features/tasks/cache';
import { StuckBanner } from '@/features/tasks/StuckBanner';
import { useSessionRequests } from '@/features/hitl/session-requests';
import { runNotes, runRecorded, useRunDefaults } from '@/features/chat/runDefaults';
import { LiveSession, liveForced, type LiveNotes } from '@/features/live';
import { DotfilesRefresh } from '@/features/dotfiles/DotfilesRefresh';
import { TranscriptView } from '@/features/transcripts';
import { IdentityStrip } from './IdentityStrip';
import {
  actionFailure,
  cancelNotice,
  chatClosedReason,
  loadFailure,
  sessionTone,
  stopNotice,
  workspaceFor,
  type LoadFailure,
  type Notice
} from './model';
import {
  useAttention,
  useNativeSession,
  useSessionActions,
  useSessionDetail,
  useTasks,
  useWorkspaces
} from './queries';
import { SessionChatSlot } from './SessionChatSlot';
import { WebFetchSection } from './WebFetchSection';
import { WorkspaceLifecycleBadge, WorkspacePublicationBadge } from './WorkspaceBadges';

/**
 * The live view with the session's requests at the end of its transcript. An approval or question
 * in an A2A turn is answered through the A2A task, not the runner (kagent #90), so it shows here as
 * the same card the chat view shows.
 */
function LiveWithRequests({
  sessionId,
  onFallback,
  notes,
  stuck
}: {
  sessionId: string;
  /** The session's task is stuck: the live view says so, not "working". */
  stuck?: boolean;
  onFallback: () => void;
  /** Whose choice the session's model and effort are, for the session controls chip. */
  notes?: LiveNotes;
}) {
  const { pending } = useSessionRequests(sessionId);
  return (
    <LiveSession
      sessionId={sessionId}
      onFallback={onFallback}
      requests={(skip) => <SessionRequests sessionId={sessionId} skip={skip} />}
      pending={pending}
      stuck={stuck}
      notes={notes}
      sections={() => <WebFetchSection sessionId={sessionId} />}
    />
  );
}

/** A session can be cancelled while it is live. Finished sessions cannot be cancelled again. */
const CANCELLABLE: SessionStatus[] = ['active', 'pending', 'idle', 'waiting_on_user'];

/** Clear is offered for these endings, as in the frozen app. A superseded attempt is not cleared here. */
const CLEARABLE: SessionStatus[] = ['completed', 'failed', 'cancelled'];

/**
 * The most the page may be tall: from its top edge to the bottom of the visible viewport, so a soft
 * keyboard that covers the bottom pushes the composer up. The page's height otherwise comes from its
 * container (`h-full`), so the bottom tab bar and an offline banner that appears later are already
 * accounted for. Null where the browser has no visual viewport. It is measured again when the viewport
 * resizes and when the container does, not when the page scrolls.
 */
function useVisibleMaxHeight(ref: RefObject<HTMLElement | null>, ready: boolean): number | null {
  const [maxHeight, setMaxHeight] = useState<number | null>(null);
  useLayoutEffect(() => {
    const viewport = window.visualViewport;
    const element = ref.current;
    if (!viewport || !element || !ready) return;
    const update = () => {
      const top = element.getBoundingClientRect().top;
      // Pinch-zoom shrinks the visual viewport, so it is scaled back up, as the keyboard fix needs.
      setMaxHeight(Math.max(0, Math.round(viewport.height * viewport.scale - top)));
    };
    update();
    viewport.addEventListener('resize', update);
    const container = element.parentElement;
    const observer =
      container && typeof ResizeObserver !== 'undefined' ? new ResizeObserver(update) : null;
    if (container) observer?.observe(container);
    return () => {
      viewport.removeEventListener('resize', update);
      observer?.disconnect();
    };
  }, [ref, ready]);
  return maxHeight;
}

/**
 * Switches the page between the session's conversation and its transcript. A link, so the view is
 * the URL's and Back returns to the other one.
 */
function ViewToggle({ id, transcript }: { id: string; transcript: boolean }) {
  return (
    <Button asChild variant="ghost" size="sm" className="flex-none">
      <Link
        to="/sessions/$id"
        params={{ id }}
        search={transcript ? {} : { transcript: 1 }}
        data-testid="session-view-toggle"
      >
        {transcript ? 'Conversation' : 'Transcript'}
      </Link>
    </Button>
  );
}

/**
 * From a task's conversation to the task itself: its pull request, CI, attempts and actions. It says
 * the task's state, in the Needs-you colour while the task waits on the owner, so the conversation
 * shows when the next step is on the task's page and not in the thread.
 */
function TaskLink({ view }: { view: TaskView }) {
  const needs = needsOwner(view);
  return (
    <Button asChild variant="ghost" size="sm" className="flex-none">
      <Link
        to="/tasks/$id"
        params={{ id: view.task.id }}
        data-testid="session-task-state"
        data-needs-owner={needs ? 'true' : undefined}
        title={needs ? 'This task needs you' : undefined}
        className={needs ? 'text-status-attention' : undefined}
      >
        Task {/* A phone keeps the row for the title: the word alone leads to the same page. */}
        <span className="hidden sm:inline">· {taskStatusLabel(view.task.status)}</span>
        {needs ? <span className="sr-only">, needs you</span> : null}
      </Link>
    </Button>
  );
}

/**
 * One session: its status, identity, actions, workspace and the chat slot. The session comes from
 * attention when it is listed there, and from a direct read otherwise, so a session that is not
 * in the list still opens. Each action re-reads the session once it settles (see `useSessionActions`).
 * With `transcript`, the transcript takes the conversation's place, opening at `entry` when given.
 */
export function SessionPage({
  id,
  transcript = false,
  entry
}: {
  id: string;
  transcript?: boolean;
  entry?: number;
}) {
  const navigate = useNavigate();
  const offline = useConnection().status === 'offline';
  const attention = useAttention();
  const detail = useSessionDetail(id);
  const workspaces = useWorkspaces();
  const tasks = useTasks();
  const actions = useSessionActions(id);
  const native = useNativeSession(id);
  // A supervisor falls under the owner's supervisor defaults (the worker ones when it has none),
  // every other session but the main thread under the worker ones.
  const defaultsRole = native.data?.role === 'supervisor' ? 'supervisor' : 'worker';
  const run = useRunDefaults(defaultsRole, native.data);
  const [notice, setNotice] = useState<Notice | null>(null);
  const [confirmCancel, setConfirmCancel] = useState(false);
  const [chatView, setChatView] = useState(false);

  const session = zoomSession(
    id,
    null,
    attention.data?.sessions ?? [],
    !detail.isPending,
    detail.data ?? null
  );
  const pageRef = useRef<HTMLElement>(null);
  const visibleMaxHeight = useVisibleMaxHeight(pageRef, session !== null);

  if (!session) {
    if (detail.isPending) {
      return (
        <div data-testid="session-page-loading" className="gap-sm p-md flex flex-col">
          <p role="status" className="text-muted-foreground text-body">
            Loading session...
          </p>
          <Skeleton className="h-5 w-2/5" />
          <Skeleton className="h-4 w-1/4" />
          <Skeleton className="h-24 w-full" />
        </div>
      );
    }
    return (
      <SessionFailure
        failure={loadFailure(detail.error)}
        error={detail.error}
        retrying={detail.isFetching}
        onRetry={() => void detail.refetch()}
      />
    );
  }

  const archived = Boolean(session.archived_at);
  const workspace = workspaceFor(workspaces.data ?? [], session.id);
  const task = taskForSession(tasks.data ?? [], session.id);
  // A task nobody is working on, whose session may still read active: say so, with no spinner.
  const stuck = task?.current ? stuckState(task.view) : null;
  // Stop turn is offered only while the agent reports a turn in flight. Unknown or malformed native
  // state hides it, so the page never offers a stop that has nothing to stop.
  const turnInFlight = native.data?.turn_in_flight === true;
  const canStop =
    !archived && turnInFlight && session.status !== 'failed' && session.status !== 'cancelled';
  const canCancel = CANCELLABLE.includes(session.status);
  const canArchive = CLEARABLE.includes(session.status);
  // A session whose agent runs the SDK runner is driven live. `?live=1` forces it for local work.
  // A cancelled session has no runner left to attach to: the live view would say "reconnecting…"
  // for ever, so it gets the regular view, with its record and the Clear action.
  const cancelled = session.status === 'cancelled';
  const live = !archived && !cancelled && (native.data?.live === true || liveForced()) && !chatView;
  // The header is one row live and on the transcript, so a phone keeps the screen for the log.
  const compact = live || transcript;

  function runStop() {
    setNotice(null);
    actions.stopTurn.mutate(
      { params: { path: { session_id: id } } },
      {
        onSuccess: (result) => setNotice(stopNotice(result)),
        onError: (error) => setNotice(actionFailure(error))
      }
    );
  }

  function runCancel() {
    setNotice(null);
    actions.cancel.mutate(
      { params: { path: { session_id: id } } },
      {
        onSuccess: (result) => setNotice(cancelNotice(result)),
        onError: (error) => setNotice(actionFailure(error)),
        onSettled: () => setConfirmCancel(false)
      }
    );
  }

  function runArchive() {
    setNotice(null);
    actions.archive.mutate(
      { params: { path: { session_id: id } } },
      {
        onSuccess: () => {
          void navigate({ to: '/', search: (prev) => ({ ...prev, tab: undefined }) });
        },
        onError: (error) => setNotice(actionFailure(error))
      }
    );
  }

  return (
    <article
      ref={pageRef}
      className="flex h-full min-h-0 flex-col"
      style={visibleMaxHeight === null ? undefined : { maxHeight: `${visibleMaxHeight}px` }}
    >
      <header
        className={
          compact
            ? 'gap-sm border-border-subtle px-sm py-xs flex items-center border-b'
            : 'gap-sm border-border-subtle p-md flex flex-col border-b'
        }
      >
        <div className="gap-sm flex flex-none items-center">
          <BackLink taskId={task?.view.task.id ?? null} projectId={session.project_id} />
          <span data-testid="session-status">
            <StatusBadge
              label={
                stuck ? stuck.label.toUpperCase() : statusLabel(session.status, session.needs_owner)
              }
              tone={stuck ? 'attention' : sessionTone(session)}
            />
          </span>
          {compact ? null : (
            <span className="ml-auto">
              <ViewToggle id={session.id} transcript={transcript} />
            </span>
          )}
        </div>
        <h1
          className={
            compact
              ? 'text-body min-w-0 flex-1 truncate font-medium'
              : 'text-display font-semibold break-words'
          }
        >
          {session.title}
        </h1>
        {compact && task ? <TaskLink view={task.view} /> : null}
        {compact ? <ViewToggle id={session.id} transcript={transcript} /> : null}
        {session.description && !compact ? (
          <p className="text-muted-foreground text-body break-words">{session.description}</p>
        ) : null}
      </header>

      {stuck && task ? <StuckBanner stuck={stuck} taskId={task.view.task.id} /> : null}

      {/* Shown live and not: only a session whose source moved on and that a refresh applies to. */}
      <PanelBoundary name="Dotfiles">
        <DotfilesRefresh sessionId={session.id} />
      </PanelBoundary>

      {transcript ? (
        <PanelBoundary name="Transcript">
          <TranscriptView sessionId={session.id} entry={entry} />
        </PanelBoundary>
      ) : live ? (
        <PanelBoundary name="Live session">
          <LiveWithRequests
            sessionId={session.id}
            onFallback={() => setChatView(true)}
            stuck={stuck !== null}
            notes={run ? { ...runNotes(run, defaultsRole), recorded: runRecorded(run) } : undefined}
          />
        </PanelBoundary>
      ) : (
        <>
          {/* A malformed native payload breaks only this strip; the actions above and below still work. */}
          <PanelBoundary name="Identity">
            <IdentityStrip session={session} />
          </PanelBoundary>

          {/* Stop turn is offered independently of Cancel, and only while a turn is running. */}
          <section aria-label="Session actions" className="gap-sm p-md flex flex-wrap items-center">
            {canStop ? (
              <Button
                variant="outline"
                data-testid="session-stop-turn"
                onClick={runStop}
                disabled={offline || actions.stopTurn.isPending}
              >
                {actions.stopTurn.isPending ? 'Stopping…' : 'Stop turn'}
              </Button>
            ) : null}
            {canCancel ? (
              <Button
                variant="destructive"
                data-testid="session-cancel"
                onClick={() => setConfirmCancel(true)}
                disabled={offline || actions.cancel.isPending}
              >
                Cancel session
              </Button>
            ) : null}
            {canArchive ? (
              <Button
                variant="outline"
                data-testid="archive-session"
                onClick={runArchive}
                disabled={offline || actions.archive.isPending}
              >
                {actions.archive.isPending ? 'Clearing…' : 'Clear'}
              </Button>
            ) : null}
          </section>

          {notice ? (
            <p
              data-testid="session-action-notice"
              role="alert"
              className={`px-md text-body ${notice.tone === 'warn' ? 'text-term-yellow' : 'text-term-green'}`}
            >
              {notice.text}
            </p>
          ) : null}

          {task ? (
            <p className="px-md pt-sm text-body">
              Task{' '}
              <Link
                to="/tasks/$id"
                params={{ id: task.view.task.id }}
                data-testid="session-task-link"
                className="text-foreground underline"
              >
                {task.view.task.title}
              </Link>
            </p>
          ) : null}

          {workspace ? (
            <section
              aria-label="Workspace"
              className="gap-sm p-md border-border-subtle flex flex-col border-t"
            >
              <div className="gap-sm flex flex-wrap items-center">
                <WorkspaceLifecycleBadge workspace={workspace} />
                <WorkspacePublicationBadge workspace={workspace} />
              </div>
              <div>
                <Button asChild variant="outline" size="sm">
                  <Link to="/workspaces/$id" params={{ id: workspace.workspace_id }}>
                    Manage workspace
                  </Link>
                </Button>
              </div>
            </section>
          ) : null}

          {session.status === 'completed' && session.summary ? (
            <section className="gap-xs p-md flex flex-col">
              <h3 className="text-body font-medium">Summary</h3>
              <p className="text-body break-words whitespace-pre-wrap">{session.summary}</p>
            </section>
          ) : null}

          {session.status === 'failed' && session.error ? (
            <section className="gap-xs p-md flex flex-col">
              <h3 className="text-body font-medium">Error</h3>
              <p className="text-destructive text-body break-words">{session.error}</p>
            </section>
          ) : null}

          <div className="p-md flex min-h-0 flex-1 flex-col">
            <SessionChatSlot
              sessionId={session.id}
              closedReason={chatClosedReason(session)}
              cancelled={session.status === 'cancelled'}
            />
          </div>

          <footer className="px-md pb-md">
            <Link
              to="/health"
              search={{ session_id: session.id }}
              className="text-muted-foreground text-body underline"
            >
              Orchestration health
            </Link>
          </footer>
        </>
      )}

      <ConfirmDialog
        open={confirmCancel}
        onOpenChange={setConfirmCancel}
        title="Cancel this session?"
        description="Its agent is stopped."
        confirmLabel="Yes, cancel"
        cancelLabel="Keep it running"
        destructive
        pending={actions.cancel.isPending}
        onConfirm={runCancel}
      />
    </article>
  );
}

function SessionFailure({
  failure,
  error,
  retrying,
  onRetry
}: {
  failure: LoadFailure;
  error: unknown;
  retrying: boolean;
  onRetry: () => void;
}) {
  if (failure === 'not-found') {
    return (
      <section data-testid="session-not-found" className="gap-md p-md flex flex-col">
        <h1 className="text-display font-semibold">Session not found</h1>
        <p className="text-muted-foreground text-body">
          It doesn&apos;t exist, or you don&apos;t have access to it.
        </p>
        <div>
          <Button asChild variant="outline">
            <Link to="/" search={(prev) => ({ ...prev, tab: undefined })}>
              Back to home
            </Link>
          </Button>
        </div>
      </section>
    );
  }
  if (failure === 'server') {
    return (
      <div className="p-md">
        <ErrorRecovery
          title="Server error"
          message="Mainloop returned a server error. Reload to try again."
        />
      </div>
    );
  }
  if (failure === 'unreachable') {
    return (
      <div className="p-md">
        <ErrorRecovery
          title="Can't reach the Mainloop backend."
          message="Check the connection, then retry."
          onRetry={onRetry}
          pending={retrying}
        />
      </div>
    );
  }
  return (
    <div className="p-md">
      <ErrorRecovery
        title="Could not load session"
        message={error instanceof Error ? error.message : 'Unknown error.'}
        onRetry={onRetry}
        pending={retrying}
      />
    </div>
  );
}

/** Back goes up one level: the session's task, then its project, then the sessions home. */
function BackLink({ taskId, projectId }: { taskId: string | null; projectId: string | null }) {
  if (taskId) {
    return (
      <Button asChild variant="ghost" size="icon">
        <Link to="/tasks/$id" params={{ id: taskId }} aria-label="Back to task">
          <ArrowLeft aria-hidden="true" />
        </Link>
      </Button>
    );
  }
  if (projectId) {
    return (
      <Button asChild variant="ghost" size="icon">
        <Link to="/projects/$id" params={{ id: projectId }} aria-label="Back to project">
          <ArrowLeft aria-hidden="true" />
        </Link>
      </Button>
    );
  }
  return (
    <Button asChild variant="ghost" size="icon">
      <Link to="/" search={(prev) => ({ ...prev, tab: undefined })} aria-label="Back">
        <ArrowLeft aria-hidden="true" />
      </Link>
    </Button>
  );
}
