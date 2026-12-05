import { useId, useState } from 'react';
import { ErrorRecovery } from '@/components/shared/error-recovery';
import { Button } from '@/components/ui/button';
import { useProjectHarness, useSelectProjectHarness } from './queries';
import { failureText, harnessText, projectHarnessSchema, type ProjectHarness } from './model';

/** The select's value for no Harness: a Harness name is never empty. */
const NONE = '';

/**
 * The kagent Harness the project's workspaces run on: the current one, and a select of the names
 * the operator declared plus none. Only workspaces created afterwards use a change.
 */
export function HarnessSection({ projectId }: { projectId: string }) {
  const read = useProjectHarness(projectId);
  const select = useSelectProjectHarness(projectId);
  const view =
    read.data && projectHarnessSchema.safeParse(read.data).success ? read.data : undefined;

  const save = (value: string | null) =>
    select.mutate({ params: { path: { project_id: projectId } }, body: { harness: value } });

  return (
    <section
      aria-labelledby="project-harness-heading"
      className="gap-md p-md border-border flex flex-col border"
      data-testid="project-harness"
    >
      <h3 id="project-harness-heading" className="text-title font-semibold">
        Harness
      </h3>

      {read.isPending ? (
        <p role="status" className="text-muted-foreground text-body">
          Loading the Harness…
        </p>
      ) : null}

      {read.isError && !view ? (
        <ErrorRecovery
          title="Could not load the Harness."
          message={failureText(read.error)}
          onRetry={() => void read.refetch()}
          retryLabel="Try again"
          pending={read.isFetching}
        />
      ) : null}

      {read.data && !view ? (
        <ErrorRecovery
          title="Could not load the Harness."
          message="Mainloop sent a Harness that does not match the contract."
        />
      ) : null}

      {view ? (
        <HarnessForm
          // The select starts again from the saved value whenever that changes.
          key={view.harness ?? NONE}
          view={view}
          busy={select.isPending}
          saveError={select.error ? failureText(select.error) : null}
          onSave={save}
        />
      ) : null}
    </section>
  );
}

function HarnessForm({
  view,
  busy,
  saveError,
  onSave
}: {
  view: ProjectHarness;
  busy: boolean;
  saveError: string | null;
  onSave: (value: string | null) => void;
}) {
  const fieldId = useId();
  const hintId = useId();
  const [draft, setDraft] = useState(view.harness ?? NONE);
  // A stored name the operator no longer declares stays visible, so the select shows what is saved.
  const names =
    view.harness !== null && !view.harnesses.includes(view.harness)
      ? [...view.harnesses, view.harness]
      : view.harnesses;
  const canSave = draft !== (view.harness ?? NONE) && !busy;

  return (
    <div className="gap-md flex flex-col">
      <p className="text-body" data-testid="project-harness-current">
        Current: {harnessText(view.harness)}
      </p>

      <form
        className="gap-sm flex flex-col"
        onSubmit={(event) => {
          event.preventDefault();
          if (canSave) onSave(draft === NONE ? null : draft);
        }}
      >
        <label htmlFor={fieldId} className="text-body">
          Harness
        </label>
        <div className="gap-sm flex flex-wrap items-center">
          <select
            id={fieldId}
            className="border-border bg-background text-foreground px-md min-h-control text-field border"
            value={draft}
            disabled={busy}
            aria-describedby={hintId}
            onChange={(event) => setDraft(event.target.value)}
          >
            <option value={NONE}>{harnessText(null)}</option>
            {names.map((name) => (
              <option key={name} value={name}>
                {view.harnesses.includes(name) ? name : `${name} (no longer declared)`}
              </option>
            ))}
          </select>
          <Button type="submit" disabled={!canSave}>
            {busy ? 'Saving…' : 'Save Harness'}
          </Button>
        </div>
        <p id={hintId} className="text-muted-foreground text-body">
          Only workspaces created afterwards use it; running ones keep theirs.
        </p>

        {saveError ? (
          <p role="alert" className="text-destructive text-body">
            {saveError}. The Harness was not changed.
          </p>
        ) : null}
      </form>
    </div>
  );
}
