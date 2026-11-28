import type { components } from '@/api/schema.gen';

/** The content types a chat file may have, per the contract's enum. */
export type AllowedFileType = components['schemas']['SessionFileMediaType'];

/** Largest file the backend takes, decoded. The upload body is base64 JSON, capped to fit. */
export const MAX_FILE_BYTES = 10 * 1024 * 1024;
/** Most files one message carries. */
export const MAX_FILES = 5;

const BY_EXTENSION: Record<string, AllowedFileType> = {
  pdf: 'application/pdf',
  txt: 'text/plain',
  text: 'text/plain',
  log: 'text/plain',
  csv: 'text/csv',
  md: 'text/markdown',
  markdown: 'text/markdown',
  json: 'application/json'
};

const ALLOWED: ReadonlySet<string> = new Set(Object.values(BY_EXTENSION));

/** What the file picker offers. */
export const FILE_ACCEPT = [...Object.keys(BY_EXTENSION).map((ext) => `.${ext}`), ...ALLOWED].join(
  ','
);

export const FILE_TYPES_HELP = 'PDF, text, CSV, Markdown or JSON, up to 10MB.';

/**
 * The content type to upload a file as, or null when it is not one the chat takes. The browser's
 * own type wins when it is allowed; some systems report no type, or a spreadsheet type for a CSV,
 * so the extension decides otherwise.
 */
export function fileMediaType(file: Pick<File, 'name' | 'type'>): AllowedFileType | null {
  if (ALLOWED.has(file.type)) return file.type as AllowedFileType;
  const dot = file.name.lastIndexOf('.');
  if (dot < 0) return null;
  return BY_EXTENSION[file.name.slice(dot + 1).toLowerCase()] ?? null;
}

/** One file attached to the composer, read into memory as base64 (no `data:` prefix). */
export interface PendingFile {
  name: string;
  mediaType: AllowedFileType;
  data: string;
  sizeBytes: number;
}

/** Reads a file's bytes as base64 for the upload body. */
export function fileToPendingFile(file: File, mediaType: AllowedFileType): Promise<PendingFile> {
  return new Promise((resolve, reject) => {
    const reader = new FileReader();
    reader.onload = () => {
      const result = reader.result;
      if (typeof result !== 'string') {
        reject(new Error('Could not read the file'));
        return;
      }
      const comma = result.indexOf(',');
      resolve({
        name: file.name,
        mediaType,
        data: comma >= 0 ? result.slice(comma + 1) : result,
        sizeBytes: file.size
      });
    };
    reader.onerror = () => reject(reader.error ?? new Error('Could not read the file'));
    reader.readAsDataURL(file);
  });
}

/** `1.2 MB`, `340 KB`, `12 B`: a size for a chip. */
export function formatBytes(bytes: number): string {
  if (bytes < 1024) return `${bytes} B`;
  if (bytes < 1024 * 1024) return `${Math.round(bytes / 1024)} KB`;
  return `${(bytes / (1024 * 1024)).toFixed(1)} MB`;
}

/** Saves a file's bytes (base64) as a download in the browser. */
export function saveFile(file: { name: string; media_type: string; data: string }): void {
  const binary = atob(file.data);
  const bytes = new Uint8Array(binary.length);
  for (let i = 0; i < binary.length; i++) bytes[i] = binary.charCodeAt(i);
  const url = URL.createObjectURL(new Blob([bytes], { type: file.media_type }));
  const link = document.createElement('a');
  link.href = url;
  link.download = file.name;
  link.rel = 'noopener';
  document.body.append(link);
  link.click();
  link.remove();
  URL.revokeObjectURL(url);
}
