import { Download, Paperclip } from 'lucide-react';
import { useState } from 'react';
import { fetchClient } from '@/api';
import type { Message } from '@/lib/contract';
import { formatBytes, saveFile } from './fileLimits';

type MessageFile = NonNullable<Message['files']>[number];

/**
 * The files a message carries, each with its name and size and a download. A file the owner just
 * attached shows as a plain chip until the backend has recorded it (its id is not a real one yet).
 */
export function MessageFiles({ message }: { message: Message }) {
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState<string | null>(null);
  const files = message.files ?? [];
  if (files.length === 0) return null;

  async function download(file: MessageFile) {
    setError(null);
    setBusy(file.id);
    try {
      const { data } = await fetchClient.GET('/sessions/{session_id}/files/{file_id}', {
        params: { path: { session_id: message.conversation_id, file_id: file.id } }
      });
      if (!data) throw new Error('no file');
      saveFile(data);
    } catch {
      setError(`Could not download ${file.name}. Try again.`);
    } finally {
      setBusy(null);
    }
  }

  return (
    <div className="mt-sm gap-xs flex flex-col" data-testid="message-files">
      <ul className="gap-xs flex flex-wrap">
        {files.map((file) => {
          const label = `${file.name} · ${formatBytes(file.size_bytes)}`;
          return (
            <li key={file.id}>
              {file.id.startsWith('pending-') ? (
                <span
                  className="border-border text-muted-foreground px-sm min-h-control text-body inline-flex items-center gap-1 border"
                  data-testid="message-file"
                >
                  <Paperclip className="size-3.5" aria-hidden="true" />
                  {label}
                </span>
              ) : (
                <button
                  type="button"
                  onClick={() => void download(file)}
                  disabled={busy === file.id}
                  aria-label={`Download ${label}`}
                  data-testid="message-file"
                  className="border-border text-foreground hover:bg-accent px-sm min-h-control text-body inline-flex items-center gap-1 border disabled:opacity-60"
                >
                  <Download className="size-3.5" aria-hidden="true" />
                  {label}
                </button>
              )}
            </li>
          );
        })}
      </ul>
      {error ? (
        <p className="text-destructive text-body" role="alert" data-testid="message-file-error">
          {error}
        </p>
      ) : null}
    </div>
  );
}
