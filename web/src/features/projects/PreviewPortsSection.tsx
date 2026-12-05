import { useState } from 'react';
import { ErrorRecovery } from '@/components/shared/error-recovery';
import { Button } from '@/components/ui/button';
import { failureText } from './model';
import { usePreviewPorts, useUpdatePreviewPorts } from './queries';

/** The server's bound (api/openapi.yaml ProjectPreviewPorts). */
export const MAX_PREVIEW_PORTS = 16;

const PORT_NAME = /^[a-z][a-z0-9-]{0,31}$/;

export interface PreviewPort {
  name: string;
  number: number;
}

const lines = (draft: string) =>
  draft
    .split('\n')
    .map((line) => line.trim())
    .filter(Boolean);

/**
 * The draft as preview ports: one `name=number` per line, blank lines skipped, checked as the
 * server checks them (name, range, unique name and number, at most 16).
 */
export function portsFromDraft(draft: string): { ports: PreviewPort[]; error: string | null } {
  const ports: PreviewPort[] = [];
  for (const line of lines(draft)) {
    const [, name = '', digits = ''] = /^([^=\s]+)\s*=\s*(\d+)$/.exec(line) ?? [];
    const number = Number(digits);
    if (!PORT_NAME.test(name) || !Number.isInteger(number) || number < 1 || number > 65535) {
      return {
        ports,
        error: `"${line}" is not a port. Write name=number, for example web=3000; names are lowercase letters, digits and dashes, starting with a letter.`
      };
    }
    if (ports.some((port) => port.name === name || port.number === number)) {
      return { ports, error: 'Each port needs its own name and number.' };
    }
    ports.push({ name, number });
  }
  if (ports.length > MAX_PREVIEW_PORTS) {
    return { ports, error: `At most ${MAX_PREVIEW_PORTS} ports; this has ${ports.length}.` };
  }
  return { ports, error: null };
}

const portsText = (ports: PreviewPort[]) =>
  ports.map((port) => `${port.name}=${port.number}`).join('\n');

function readPorts(data: unknown): PreviewPort[] | null {
  if (typeof data !== 'object' || data === null) return null;
  const { ports } = data as { ports?: unknown };
  const ok =
    Array.isArray(ports) &&
    ports.every(
      (port: unknown) =>
        typeof port === 'object' &&
        port !== null &&
        typeof (port as PreviewPort).name === 'string' &&
        Number.isInteger((port as PreviewPort).number)
    );
  return ok ? (ports as PreviewPort[]) : null;
}

/**
 * The project's preview ports: the ports every new workspace of the project declares, so its
 * preview links reach them. Changing them affects workspaces created afterwards only.
 */
export function PreviewPortsSection({ projectId }: { projectId: string }) {
  const read = usePreviewPorts(projectId);
  const update = useUpdatePreviewPorts(projectId);
  const saved = read.data === undefined ? undefined : readPorts(read.data);

  return (
    <section
      id="preview-ports"
      aria-labelledby="preview-ports-heading"
      className="gap-md p-md border-border flex flex-col border"
      data-testid="preview-ports"
    >
      <h3 id="preview-ports-heading" className="text-title font-semibold">
        Preview ports
      </h3>
      <p className="text-muted-foreground text-body">
        The ports the preview links of this project&apos;s workspaces reach. Workspaces created
        after a save use the new ports; existing ones keep theirs.
      </p>

      {read.isPending ? (
        <p role="status" className="text-muted-foreground text-body">
          Loading preview ports…
        </p>
      ) : null}

      {read.isError ? (
        <ErrorRecovery
          title="Couldn't load the preview ports."
          message={failureText(read.error)}
          onRetry={() => void read.refetch()}
          retryLabel="Retry loading preview ports"
          pending={read.isFetching}
        />
      ) : null}

      {saved === null ? (
        <ErrorRecovery
          title="Couldn't load the preview ports."
          message="Mainloop sent preview ports that do not match the contract."
        />
      ) : null}

      {saved ? (
        <PortsForm
          // Saved or re-read ports start a fresh draft from them.
          key={portsText(saved)}
          saved={saved}
          busy={update.isPending}
          saveError={update.error ? failureText(update.error) : null}
          onSave={(ports) =>
            update.mutate({ params: { path: { project_id: projectId } }, body: { ports } })
          }
        />
      ) : null}
    </section>
  );
}

interface PortsFormProps {
  saved: PreviewPort[];
  busy: boolean;
  saveError: string | null;
  onSave: (ports: PreviewPort[]) => void;
}

function PortsForm({ saved, busy, saveError, onSave }: PortsFormProps) {
  const [draft, setDraft] = useState(portsText(saved));
  const { ports, error } = portsFromDraft(draft);
  const changed = portsText(ports) !== portsText(saved);

  return (
    <form
      className="gap-md flex flex-col"
      onSubmit={(event) => {
        event.preventDefault();
        if (changed && !error && !busy) onSave(ports);
      }}
    >
      <p className="text-body">
        {saved.length === 0
          ? 'No preview ports.'
          : `Preview ports: ${saved.map((port) => `${port.name} ${port.number}`).join(', ')}`}
      </p>

      <label className="gap-xs text-body flex flex-col" htmlFor="preview-ports-draft">
        Preview ports, one name=number per line
      </label>
      <textarea
        id="preview-ports-draft"
        aria-describedby="preview-ports-hint"
        className="border-border bg-background text-foreground p-sm text-field min-h-16 border font-mono"
        value={draft}
        disabled={busy}
        spellCheck={false}
        autoCapitalize="off"
        autoCorrect="off"
        rows={2}
        onChange={(event) => setDraft(event.target.value)}
      />
      <p id="preview-ports-hint" className="text-muted-foreground text-body">
        For example <code>web=3000</code>. Each port gets a preview link in every new workspace,
        including task workspaces. At most {MAX_PREVIEW_PORTS}.
      </p>
      {error ? (
        <p role="alert" className="text-destructive text-body">
          {error}
        </p>
      ) : null}

      {saveError ? (
        <p role="alert" className="text-destructive text-body">
          {saveError}
        </p>
      ) : null}
      <Button type="submit" className="self-start" disabled={busy || !changed || Boolean(error)}>
        {busy ? 'Saving…' : 'Save'}
      </Button>
    </form>
  );
}
