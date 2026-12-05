import { useState } from 'react';
import { ErrorRecovery } from '@/components/shared/error-recovery';
import { InstructionsForm } from '@/features/projects/InstructionsForm';
import { failureText } from '@/features/projects/model';
import { OWNER_INSTRUCTIONS_EXPLANATION, ownerInstructionsSchema } from './ownerInstructions';
import { useOwnerInstructions, useUpdateOwnerInstructions } from './queries';

/**
 * The owner's standing instructions for every agent in every project
 * (docs/specs/owner-instructions.md). The draft lives here, as in a project's instructions, so
 * nothing typed is lost when the saved instructions are re-read; a draft remembers the version it
 * started from, and when the saved version moves under it (another save, or a 409 that re-read it)
 * the owner saves over the current version explicitly or discards the draft.
 */
export function OwnerInstructionsSection() {
  const instructions = useOwnerInstructions();
  const update = useUpdateOwnerInstructions();
  const [draft, setDraft] = useState<string | null>(null);
  const [base, setBase] = useState(0);

  const parsed = instructions.data
    ? ownerInstructionsSchema.safeParse(instructions.data)
    : undefined;
  const view = parsed?.success ? parsed.data : undefined;

  return (
    <section
      id="owner-instructions"
      aria-labelledby="owner-instructions-heading"
      className="gap-md flex flex-col"
      data-testid="owner-instructions"
    >
      <h2 id="owner-instructions-heading" className="text-title font-semibold">
        Instructions
      </h2>

      {instructions.isPending ? (
        <p role="status" className="text-muted-foreground text-body">
          Loading instructions…
        </p>
      ) : null}

      {instructions.isError && !view ? (
        <ErrorRecovery
          title="Could not load your instructions."
          message={failureText(instructions.error)}
          onRetry={() => void instructions.refetch()}
          retryLabel="Retry"
          pending={instructions.isFetching}
        />
      ) : null}

      {parsed && !parsed.success ? (
        <ErrorRecovery
          title="Could not load your instructions."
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
          explanation={OWNER_INSTRUCTIONS_EXPLANATION}
          label="Instructions for every agent"
          placeholder="For example: Write commit messages in plain English. Never force-push."
          conflictTestId="owner-instructions-conflict"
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
              { body: { text, expected_version: view.version } },
              { onSuccess: () => setDraft(null) }
            )
          }
        />
      ) : null}
    </section>
  );
}
