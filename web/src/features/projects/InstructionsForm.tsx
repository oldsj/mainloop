import { useId } from 'react';
import { Button } from '@/components/ui/button';
import { ApiError } from '@/api';
import { relativeTime } from '@/features/sessions/model';
import { failureText, instructionsDraft, instructionsStatus } from './model';

export interface InstructionsFormProps {
  view: { version: number; text: string; max_bytes: number; updated_at: string | null };
  draft: string | null;
  conflict: boolean;
  busy: boolean;
  /** The failed save, as the client threw it; null while there is none. */
  saveError: unknown;
  /** What the instructions are for, shown under their status. */
  explanation: string;
  /** The text box's label. */
  label: string;
  placeholder: string;
  /** The test id of the notice shown when the saved version moved under the draft. */
  conflictTestId: string;
  onEdit: (value: string) => void;
  onDiscard: () => void;
  onSave: (text: string) => void;
}

/**
 * Standing instructions as one versioned text: the project's and the owner's. The draft is held by
 * the caller, so nothing typed is lost when the saved text is re-read; when the saved version moves
 * under the draft (`conflict`), the current text is shown and the owner saves over it or discards.
 */
export function InstructionsForm({
  view,
  draft,
  conflict,
  busy,
  saveError,
  explanation,
  label,
  placeholder,
  conflictTestId,
  onEdit,
  onDiscard,
  onSave
}: InstructionsFormProps) {
  const sizeId = useId();
  const value = draft ?? view.text;
  const state = instructionsDraft(value, view.text, view.max_bytes);
  const canSave = draft !== null && state.changed && !state.over && !busy;
  const staleSave = saveError instanceof ApiError && saveError.status === 409;

  return (
    <div className="gap-md flex flex-col">
      <p className="text-body">{instructionsStatus(view, (iso) => relativeTime(iso))}</p>
      <p className="text-muted-foreground text-body">{explanation}</p>

      {conflict ? (
        <div role="alert" className="gap-sm flex flex-col" data-testid={conflictTestId}>
          <p className="text-term-yellow text-body">
            The instructions changed to version {view.version} while you were editing. Your draft is
            kept. Review the current version, then save over it or discard your draft.
          </p>
          <details className="text-body" open>
            <summary className="py-sm min-h-control cursor-pointer">
              Current version {view.version}
            </summary>
            <pre className="p-sm border-border text-caption border font-mono break-words whitespace-pre-wrap">
              {view.text || '(empty)'}
            </pre>
          </details>
        </div>
      ) : null}

      <form
        className="gap-md flex flex-col"
        onSubmit={(event) => {
          event.preventDefault();
          if (canSave) onSave(value);
        }}
      >
        <label className="gap-xs text-body flex flex-col">
          {label}
          <textarea
            aria-describedby={sizeId}
            className="border-input bg-background text-foreground p-sm text-field w-full rounded-none border font-mono"
            rows={10}
            value={value}
            disabled={busy}
            placeholder={placeholder}
            onChange={(event) => onEdit(event.target.value)}
          />
        </label>
        <p
          id={sizeId}
          className={state.over ? 'text-destructive text-body' : 'text-muted-foreground text-body'}
        >
          {state.bytes.toLocaleString()} of {view.max_bytes.toLocaleString()} bytes
          {state.over ? ` (${(state.bytes - view.max_bytes).toLocaleString()} over)` : ''}
        </p>

        {saveError && !(staleSave && conflict) ? (
          <p role="alert" className="text-destructive text-body">
            {failureText(saveError)}
          </p>
        ) : null}

        <div className="gap-sm flex flex-wrap">
          <Button type="submit" disabled={!canSave}>
            {busy
              ? 'Saving…'
              : conflict
                ? `Save over version ${view.version}`
                : 'Save instructions'}
          </Button>
          {draft !== null ? (
            <Button type="button" variant="outline" onClick={onDiscard} disabled={busy}>
              Discard draft
            </Button>
          ) : null}
        </div>
      </form>
    </div>
  );
}
