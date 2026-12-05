import { useState } from 'react';
import { ErrorRecovery } from '@/components/shared/error-recovery';
import { InstructionsForm } from './InstructionsForm';
import { useInstructionVersions, useInstructions, useUpdateInstructions } from './queries';
import {
  failureText,
  instructionVersionListSchema,
  INSTRUCTIONS_EXPLANATION,
  projectInstructionsSchema
} from './model';

/**
 * The owner's standing instructions for the project's agents (docs/specs/project-context.md).
 *
 * The draft lives here rather than in a form that remounts, so nothing the owner typed is lost when
 * the saved instructions are re-read. A draft remembers the version it started from: when the saved
 * version moves under it (another save, or a 409 that re-read it) the section shows the current text
 * and the owner saves over it explicitly or discards the draft.
 */
export function InstructionsSection({ projectId }: { projectId: string }) {
  const instructions = useInstructions(projectId);
  const update = useUpdateInstructions(projectId);
  const [draft, setDraft] = useState<string | null>(null);
  const [base, setBase] = useState(0);

  const parsed = instructions.data
    ? projectInstructionsSchema.safeParse(instructions.data)
    : undefined;
  const view = parsed?.success ? parsed.data : undefined;

  return (
    <section
      aria-labelledby="instructions-heading"
      className="gap-md p-md border-border flex flex-col border"
      data-testid="instructions"
    >
      <h3 id="instructions-heading" className="text-title font-semibold">
        Instructions
      </h3>

      {instructions.isPending ? (
        <p role="status" className="text-muted-foreground text-body">
          Loading instructions…
        </p>
      ) : null}

      {instructions.isError && !view ? (
        <ErrorRecovery
          title="Could not load the instructions."
          message={failureText(instructions.error)}
          onRetry={() => void instructions.refetch()}
          retryLabel="Retry"
          pending={instructions.isFetching}
        />
      ) : null}

      {parsed && !parsed.success ? (
        <ErrorRecovery
          title="Could not load the instructions."
          message="Mainloop sent instructions that do not match the contract."
        />
      ) : null}

      {view ? (
        <InstructionsForm
          view={view}
          draft={draft}
          conflict={draft !== null && base !== view.version}
          busy={update.isPending}
          saveError={update.error ?? null}
          explanation={INSTRUCTIONS_EXPLANATION}
          label="Instructions for agents"
          placeholder="For example: UI demos use fictional data. Ask before changing billing."
          conflictTestId="instructions-conflict"
          onEdit={(value) => {
            if (draft === null) setBase(view.version);
            setDraft(value);
          }}
          onDiscard={() => {
            setDraft(null);
            update.reset();
          }}
          onSave={(text) =>
            update.mutate(
              {
                params: { path: { project_id: projectId } },
                body: { text, expected_version: view.version }
              },
              { onSuccess: () => setDraft(null) }
            )
          }
        />
      ) : null}

      {view && view.version > 0 ? <EarlierVersions projectId={projectId} /> : null}
    </section>
  );
}

/** Earlier versions, read when the owner opens the list. */
function EarlierVersions({ projectId }: { projectId: string }) {
  const [open, setOpen] = useState(false);
  const versions = useInstructionVersions(projectId, open);
  const parsed = versions.data ? instructionVersionListSchema.safeParse(versions.data) : undefined;

  return (
    <details className="text-body" onToggle={(event) => setOpen(event.currentTarget.open)}>
      <summary className="py-sm min-h-control cursor-pointer">Earlier versions</summary>
      {versions.isPending && open ? (
        <p role="status" className="text-muted-foreground">
          Loading versions…
        </p>
      ) : null}
      {versions.isError ? (
        <ErrorRecovery
          title="Could not load earlier versions."
          message={failureText(versions.error)}
          onRetry={() => void versions.refetch()}
          retryLabel="Retry"
          pending={versions.isFetching}
        />
      ) : null}
      {parsed && !parsed.success ? (
        <p className="text-destructive">Mainloop sent versions that do not match the contract.</p>
      ) : null}
      {parsed?.success ? (
        <ol className="gap-sm pt-sm flex flex-col">
          {parsed.data.versions.map((v) => (
            <li key={v.version} className="gap-xs flex flex-col">
              <span>
                Version {v.version},{' '}
                <time dateTime={v.created_at}>{new Date(v.created_at).toLocaleString()}</time>
              </span>
              <pre className="p-sm border-border text-caption border font-mono break-words whitespace-pre-wrap">
                {v.text || '(cleared)'}
              </pre>
            </li>
          ))}
        </ol>
      ) : null}
    </details>
  );
}
