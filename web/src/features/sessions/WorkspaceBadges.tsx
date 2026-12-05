import { StatusBadge } from '@/components/shared/status-badge';
import type { WorkspaceBadgeFields } from './model';
import { workspaceStateWord, workspaceTone } from './model';

/**
 * The workspace's observed state as a status word, with the backend's detail on hover. `className`
 * lets a filled row override the tone colour.
 */
export function WorkspaceLifecycleBadge({
  workspace,
  className
}: {
  workspace: WorkspaceBadgeFields;
  className?: string;
}) {
  const state = workspace.observed_state;
  return (
    <span data-testid="workspace-lifecycle-badge" title={workspace.detail ?? `Workspace ${state}.`}>
      <StatusBadge
        label={`WS ${workspaceStateWord(state).toUpperCase()}`}
        tone={workspaceTone(state)}
        className={className}
      />
    </span>
  );
}

