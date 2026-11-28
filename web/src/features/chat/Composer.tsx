import { Paperclip, X } from 'lucide-react';
import {
  useEffect,
  useId,
  useLayoutEffect,
  useRef,
  useState,
  type ClipboardEvent,
  type DragEvent,
  type KeyboardEvent,
  type ReactNode
} from 'react';
import { CONVERSATION } from '@/components/shared/measure';
import { cn } from '@/components/ui/cn';
import { clearDraft, loadDraft, NEW_CONVERSATION, saveDraft } from './drafts';
import {
  FILE_ACCEPT,
  FILE_TYPES_HELP,
  fileMediaType,
  fileToPendingFile,
  formatBytes,
  MAX_FILE_BYTES,
  MAX_FILES,
  type PendingFile
} from './fileLimits';
import {
  fileToPendingImage,
  imageDataUrl,
  isAllowedImageType,
  MAX_IMAGE_BYTES,
  type AllowedImageType,
  type PendingImage
} from './imageLimits';
import { activeSlashToken, matchSlashCommands, type SlashCommandSpec } from './slashCommand';

const MAX_HEIGHT_PX = 160;
/** Anthropic's Messages API accepts at most this many images in one request. */
const MAX_IMAGES = 20;

export interface ComposerProps {
  /** Which draft this box holds: the conversation id, or `new` before there is one. */
  draftKey: string;
  /** A send on this thread (this box's own, or another's, such as Retry) is pending. */
  busy: boolean;
  /**
   * A turn is in flight on the thread. Shown in the placeholder only: a send while a turn is open
   * is durably queued behind it rather than refused, so this never disables the box.
   */
  turnBusy?: boolean;
  /** The thread has not been read yet, so the draft's conversation is not known. */
  loading?: boolean;
  /** The first read of the thread failed, so there is nothing to send to. */
  unavailable?: boolean;
  /** The backend is unreachable. The draft is kept and sending is off. */
  offline: boolean;
  /** The thread takes no more messages, so the box is locked. The thread says why. */
  closed?: boolean;
  /** What the locked box says in place of its text. */
  closedPlaceholder?: string;
  /**
   * Sends the text, and any pasted images and attached files. Resolves true once the backend
   * recorded the message; false puts the text back in the box. The caller clears the stored draft
   * on success.
   */
  onSend: (text: string, images?: PendingImage[], files?: PendingFile[]) => Promise<boolean>;
  /**
   * Text to put in the box once, unsent, with the caret at its end. The box keeps any text already
   * there after it. The caller clears the prefill from its own state in `onPrefillUsed`.
   */
  prefill?: string;
  onPrefillUsed?: () => void;
  /**
   * Accepts a pasted or dropped image, read into memory and shown as a thumbnail before send. Only
   * the main chat sets this: a worker session's composer stays text-only.
   */
  allowImages?: boolean;
  /**
   * Offers an attach button, and accepts a dropped file: a PDF, or a text, CSV, Markdown or JSON
   * file, up to 10MB. Off where the thread has no session to upload to yet.
   */
  allowFiles?: boolean;
  /**
   * Slash commands the autosuggest dropdown offers. Omitted where the box takes no local commands,
   * such as a session's own composer: typed text there always goes to the thread as a message.
   */
  commands?: readonly SlashCommandSpec[];
  /** The session's current /model and /effort override, null for the provider's default. Omitted
   * before the thread's native state has loaded. */
  modelEffort?: { model: string | null; effort: string | null } | null;
  /** The session controls chip, shown before the model and effort line. Only the main thread has one. */
  controls?: ReactNode;
}

function placeholder(
  offline: boolean,
  working: boolean,
  loading: boolean,
  unavailable: boolean,
  closed: string | null,
  hasCommands: boolean
) {
  if (offline) return 'Backend unreachable…';
  if (unavailable) return 'Thread did not load…';
  if (closed) return closed;
  if (loading) return 'Loading…';
  if (working) return 'Working…';
  return hasCommands ? 'Message, or / for commands' : 'Message';
}

/**
 * The text box and its send button, drawn as the live view's composer is. Enter sends, Shift+Enter adds a line, IME composition never sends.
 * When `commands` names slash commands, a leading `/` opens an autosuggest dropdown: Up/Down moves
 * the highlight, Tab accepts it, Enter accepts it too unless the typed name is already exact (then
 * it sends), and Escape dismisses the dropdown without accepting.
 */
export function Composer({
  draftKey,
  busy,
  turnBusy = false,
  loading = false,
  unavailable = false,
  offline,
  closed = false,
  closedPlaceholder = 'Closed to new messages',
  onSend,
  prefill,
  onPrefillUsed,
  allowImages = false,
  allowFiles = false,
  commands,
  modelEffort,
  controls
}: ComposerProps) {
  const [text, setText] = useState(() => loadDraft(draftKey));
  const [shownKey, setShownKey] = useState(draftKey);
  const [sending, setSending] = useState(false);
  const [images, setImages] = useState<PendingImage[]>([]);
  const [imageError, setImageError] = useState<string | null>(null);
  const [files, setFiles] = useState<PendingFile[]>([]);
  const [fileError, setFileError] = useState<string | null>(null);
  const picker = useRef<HTMLInputElement>(null);
  const input = useRef<HTMLTextAreaElement>(null);
  // The prefill last applied, so one prefill fills the box once even while its caller re-renders.
  const appliedPrefill = useRef<string | undefined>(undefined);
  // Set when a prefill lands, so the caret moves to its end once the box can take focus.
  const caretToEnd = useRef(false);

  const listboxId = useId();
  const [caret, setCaret] = useState(0);
  const [highlight, setHighlight] = useState(0);
  const [dismissed, setDismissed] = useState(false);
  // Set when a command is accepted, so the caret lands just after the inserted completion.
  const pendingCaret = useRef<number | null>(null);
  // The active token's query last seen, so the highlight resets and a dismissal lifts only when it
  // actually changes, not on every render.
  const prevQuery = useRef<string | null>(null);

  const token = commands?.length ? activeSlashToken(text, caret) : null;
  // Adjusted while rendering, not in an effect, so the dropdown never flashes its old selection or a
  // dismissal that no longer applies.
  let dismissedNow = dismissed;
  if (token) {
    if (token.query !== prevQuery.current) {
      prevQuery.current = token.query;
      if (highlight !== 0) setHighlight(0);
      if (dismissed) {
        setDismissed(false);
        dismissedNow = false;
      }
    }
  } else if (prevQuery.current !== null) {
    prevQuery.current = null;
    if (dismissed) {
      setDismissed(false);
      dismissedNow = false;
    }
  }
  const matches = token ? matchSlashCommands(commands ?? [], token.query) : [];
  const menuOpen = token !== null && matches.length > 0 && !dismissedNow;
  const highlightIndex = Math.min(highlight, Math.max(matches.length - 1, 0));

  // A different conversation shows its own draft. Adjusted while rendering, not in an effect, so
  // the old text never flashes under the new key.
  if (shownKey !== draftKey) {
    setShownKey(draftKey);
    const stored = loadDraft(draftKey);
    if (shownKey === NEW_CONVERSATION && text) {
      // The main thread has no conversation id until its first read. Text typed or prefilled before
      // then moves to the conversation's draft, ahead of any draft it already holds.
      const carried = stored ? text + stored : text;
      clearDraft(shownKey);
      saveDraft(draftKey, carried);
      setText(carried);
    } else {
      setText(stored);
    }
  }

  const disabled = busy || loading || unavailable || offline || closed || sending;

  // Grow with the text up to a few lines, then scroll.
  useLayoutEffect(() => {
    const el = input.current;
    if (!el) return;
    el.style.height = 'auto';
    el.style.height = `${Math.min(el.scrollHeight, MAX_HEIGHT_PX)}px`;
  }, [text]);

  useEffect(() => {
    if (!prefill) appliedPrefill.current = undefined;
    if (!prefill || prefill === appliedPrefill.current) return;
    appliedPrefill.current = prefill;
    const existing = loadDraft(draftKey);
    // A draft that already starts with this prefill (New task clicked twice) is left as it is.
    const next = existing.startsWith(prefill)
      ? existing
      : existing.trim()
        ? prefill + existing
        : prefill;
    setText(next);
    saveDraft(draftKey, next);
    caretToEnd.current = true;
    onPrefillUsed?.();
  }, [prefill, draftKey, onPrefillUsed]);

  // The caret goes to the end of a prefill once the box is enabled, so the owner can type on.
  useEffect(() => {
    const el = input.current;
    if (!caretToEnd.current || disabled || !el) return;
    caretToEnd.current = false;
    el.focus();
    el.setSelectionRange(el.value.length, el.value.length);
  }, [disabled, text]);

  // Hand focus back when the box unlocks, unless the owner moved it somewhere else.
  const wasDisabled = useRef(disabled);
  useEffect(() => {
    if (wasDisabled.current && !disabled && document.activeElement === document.body) {
      input.current?.focus();
    }
    wasDisabled.current = disabled;
  }, [disabled]);

  // The caret goes just past an accepted command's trailing space, so the owner can type its
  // arguments straight away.
  useEffect(() => {
    const el = input.current;
    if (pendingCaret.current === null || !el) return;
    const pos = pendingCaret.current;
    pendingCaret.current = null;
    el.focus();
    el.setSelectionRange(pos, pos);
    setCaret(pos);
  }, [text]);

  function change(next: string) {
    setText(next);
    saveDraft(draftKey, next);
  }

  /** Reads accepted image files into memory and adds them as pending attachments. */
  async function addFiles(files: File[]) {
    if (!allowImages || files.length === 0) return;
    const valid = files.filter(
      (file) => isAllowedImageType(file.type) && file.size <= MAX_IMAGE_BYTES
    );
    const room = Math.max(0, MAX_IMAGES - images.length);
    const accepted = valid.slice(0, room);
    if (accepted.length < files.length) {
      setImageError(
        valid.length < files.length
          ? 'Images must be PNG, JPEG, WebP or GIF, up to 5MB.'
          : `Up to ${MAX_IMAGES} images per message.`
      );
    } else {
      setImageError(null);
    }
    if (accepted.length === 0) return;
    const read = await Promise.all(
      accepted.map((file) => fileToPendingImage(file, file.type as AllowedImageType))
    );
    setImages((current) => [...current, ...read]);
  }

  /** Reads accepted files into memory and adds them as pending attachments. */
  async function addDocuments(picked: File[]) {
    if (!allowFiles || picked.length === 0) return;
    const valid = picked.filter(
      (file) => fileMediaType(file) !== null && file.size > 0 && file.size <= MAX_FILE_BYTES
    );
    const room = Math.max(0, MAX_FILES - files.length);
    const accepted = valid.slice(0, room);
    if (valid.length < picked.length) {
      setFileError(`Files must be ${FILE_TYPES_HELP}`);
    } else if (accepted.length < valid.length) {
      setFileError(`Up to ${MAX_FILES} files per message.`);
    } else {
      setFileError(null);
    }
    if (accepted.length === 0) return;
    try {
      const read = await Promise.all(
        accepted.map((file) => fileToPendingFile(file, fileMediaType(file)!))
      );
      setFiles((current) => [...current, ...read].slice(0, MAX_FILES));
    } catch {
      setFileError('Could not read the file.');
    }
  }

  function removeFile(index: number) {
    setFiles((current) => current.filter((_, i) => i !== index));
  }

  function removeImage(index: number) {
    setImages((current) => current.filter((_, i) => i !== index));
  }

  function paste(event: ClipboardEvent<HTMLTextAreaElement>) {
    if (!allowImages) return;
    const files = Array.from(event.clipboardData.items)
      .filter((item) => item.kind === 'file' && item.type.startsWith('image/'))
      .map((item) => item.getAsFile())
      .filter((file): file is File => file !== null);
    if (files.length === 0) return;
    // Only an image paste is intercepted; a plain text paste still inserts normally.
    event.preventDefault();
    void addFiles(files);
  }

  function drop(event: DragEvent<HTMLDivElement>) {
    if (!allowImages && !allowFiles) return;
    const dropped = Array.from(event.dataTransfer.files);
    // An image goes to the image strip where the box takes images; anything else is a document.
    const images = allowImages ? dropped.filter((file) => file.type.startsWith('image/')) : [];
    const documents = allowFiles ? dropped.filter((file) => !images.includes(file)) : [];
    if (images.length === 0 && documents.length === 0) return;
    event.preventDefault();
    if (images.length > 0) void addFiles(images);
    if (documents.length > 0) void addDocuments(documents);
  }

  function dragOver(event: DragEvent<HTMLDivElement>) {
    if (allowImages || allowFiles) event.preventDefault();
  }

  function acceptCommand(command: SlashCommandSpec) {
    if (!token) return;
    const insertion = `/${command.name} `;
    pendingCaret.current = insertion.length;
    change(insertion + text.slice(token.end));
  }

  async function submit() {
    const message = text.trim();
    if ((!message && images.length === 0 && files.length === 0) || disabled) return;
    setSending(true);
    setText('');
    const sentImages = images;
    const sentFiles = files;
    setImages([]);
    setFiles([]);
    setImageError(null);
    setFileError(null);
    let accepted = false;
    try {
      accepted =
        sentFiles.length > 0
          ? await onSend(message, sentImages.length > 0 ? sentImages : undefined, sentFiles)
          : sentImages.length > 0
            ? await onSend(message, sentImages)
            : await onSend(message);
    } finally {
      setSending(false);
    }
    // The caller keeps the stored draft until the backend accepts; on refusal the text and the
    // images both return.
    if (!accepted) {
      setText((current) => current || message);
      setImages((current) => (current.length > 0 ? current : sentImages));
      setFiles((current) => (current.length > 0 ? current : sentFiles));
    }
  }

  function keyDown(event: KeyboardEvent<HTMLTextAreaElement>) {
    if (menuOpen) {
      if (event.key === 'ArrowDown') {
        event.preventDefault();
        setHighlight((highlightIndex + 1) % matches.length);
        return;
      }
      if (event.key === 'ArrowUp') {
        event.preventDefault();
        setHighlight((highlightIndex - 1 + matches.length) % matches.length);
        return;
      }
      if (event.key === 'Tab') {
        event.preventDefault();
        acceptCommand(matches[highlightIndex]!);
        return;
      }
      if (event.key === 'Escape') {
        event.preventDefault();
        setDismissed(true);
        return;
      }
      // A name already typed exactly falls through to the ordinary Enter-sends behaviour below,
      // rather than re-accepting a completion that would change nothing.
      const exact = matches.some((command) => command.name === token?.query.toLowerCase());
      if (event.key === 'Enter' && !event.shiftKey && !event.nativeEvent.isComposing && !exact) {
        event.preventDefault();
        acceptCommand(matches[highlightIndex]!);
        return;
      }
    }
    if (event.key !== 'Enter' || event.shiftKey || event.nativeEvent.isComposing) return;
    event.preventDefault();
    void submit();
  }

  return (
    <div className="border-border-subtle bg-background border-t">
      {/* As wide as the transcript, so the box lines up with the messages above it. */}
      <div className={CONVERSATION}>
        {allowImages && images.length > 0 ? (
          <div className="gap-xs px-md pt-sm flex flex-wrap" data-testid="composer-images">
            {images.map((image, index) => (
              <div key={index} className="relative">
                <img
                  src={imageDataUrl(image)}
                  alt=""
                  className="border-border size-14 border object-cover"
                  data-testid="composer-image-thumbnail"
                />
                <button
                  type="button"
                  onClick={() => removeImage(index)}
                  aria-label="Remove image"
                  data-testid="composer-image-remove"
                  className="bg-background border-border text-foreground absolute -top-2 -right-2 flex size-5 items-center justify-center border"
                >
                  <X className="size-3" aria-hidden="true" />
                </button>
              </div>
            ))}
          </div>
        ) : null}
        {allowFiles && files.length > 0 ? (
          <ul className="gap-xs px-md pt-sm flex flex-wrap" data-testid="composer-files">
            {files.map((file, index) => (
              <li
                key={index}
                className="border-border text-body px-sm min-h-control inline-flex items-center gap-1 border"
                data-testid="composer-file"
              >
                <Paperclip className="size-3.5" aria-hidden="true" />
                <span className="max-w-48 truncate">{file.name}</span>
                <span className="text-muted-foreground">{formatBytes(file.sizeBytes)}</span>
                <button
                  type="button"
                  onClick={() => removeFile(index)}
                  aria-label={`Remove ${file.name}`}
                  data-testid="composer-file-remove"
                  className="text-muted-foreground hover:text-foreground"
                >
                  <X className="size-3.5" aria-hidden="true" />
                </button>
              </li>
            ))}
          </ul>
        ) : null}
        {fileError ? (
          <p
            className="text-destructive px-md pt-xs text-caption"
            role="alert"
            data-testid="composer-file-error"
          >
            {fileError}
          </p>
        ) : null}
        {imageError ? (
          <p
            className="text-destructive px-md pt-xs text-caption"
            role="alert"
            data-testid="composer-image-error"
          >
            {imageError}
          </p>
        ) : null}
        <div
          className="px-md pt-sm pb-sm relative flex shrink-0 flex-col gap-1"
          data-testid="input-bar"
          aria-busy={sending || busy || turnBusy}
          onDrop={drop}
          onDragOver={dragOver}
        >
          {menuOpen ? (
            <ul
              id={listboxId}
              role="listbox"
              aria-label="Slash commands"
              data-testid="slash-command-menu"
              className="border-border bg-popover text-popover-foreground text-body absolute inset-x-0 bottom-full z-10 mb-1 max-h-48 overflow-auto border shadow-md"
            >
              {matches.map((command, index) => (
                <li
                  key={command.name}
                  id={`${listboxId}-${command.name}`}
                  role="option"
                  aria-selected={index === highlightIndex}
                  data-testid={`slash-command-option-${command.name}`}
                  className={cn(
                    'px-md gap-sm min-h-control flex cursor-pointer items-baseline',
                    index === highlightIndex && 'bg-accent text-accent-foreground'
                  )}
                  // A press here must not blur the textarea before the completion lands.
                  onMouseDown={(event) => {
                    event.preventDefault();
                    acceptCommand(command);
                  }}
                  onMouseEnter={() => setHighlight(index)}
                >
                  <span className="text-term-accent shrink-0">/{command.name}</span>
                  <span className="text-muted-foreground truncate">{command.summary}</span>
                </li>
              ))}
            </ul>
          ) : null}
          {/* One box, as in the live view: the prompt mark, the text and the send key. */}
          <div
            className={cn(
              'border-border focus-within:border-ring pl-sm flex items-end gap-2 border p-1',
              disabled && 'opacity-60'
            )}
          >
            <span className="text-term-accent pb-1" aria-hidden="true">
              ❯
            </span>
            {allowFiles ? (
              <>
                <input
                  ref={picker}
                  type="file"
                  multiple
                  accept={FILE_ACCEPT}
                  className="hidden"
                  tabIndex={-1}
                  data-testid="composer-file-input"
                  onChange={(event) => {
                    void addDocuments(Array.from(event.target.files ?? []));
                    // The same file picked again must fire a change.
                    event.target.value = '';
                  }}
                />
                <button
                  type="button"
                  disabled={disabled}
                  onClick={() => picker.current?.click()}
                  aria-label="Attach a file"
                  data-testid="composer-attach"
                  className="text-muted-foreground hover:text-foreground size-control min-h-9 min-w-9 flex-none disabled:pointer-events-none disabled:opacity-40"
                >
                  <Paperclip className="mx-auto size-4" aria-hidden="true" />
                </button>
              </>
            ) : null}
            <textarea
              ref={input}
              rows={1}
              value={text}
              disabled={disabled}
              placeholder={placeholder(
                offline,
                busy || turnBusy,
                loading,
                unavailable,
                closed ? closedPlaceholder : null,
                (commands?.length ?? 0) > 0
              )}
              aria-label="Message"
              aria-controls={menuOpen ? listboxId : undefined}
              aria-activedescendant={
                menuOpen ? `${listboxId}-${matches[highlightIndex]!.name}` : undefined
              }
              onChange={(event) => {
                change(event.target.value);
                setCaret(event.target.selectionStart ?? event.target.value.length);
              }}
              onSelect={(event) => setCaret(event.currentTarget.selectionStart ?? 0)}
              onKeyDown={keyDown}
              onPaste={paste}
              data-testid="command-input"
              className="text-foreground placeholder:text-muted-foreground text-field max-h-[9em] min-w-0 flex-1 resize-none bg-transparent py-1 leading-snug outline-none"
            />
            <button
              type="button"
              disabled={disabled || (!text.trim() && images.length === 0 && files.length === 0)}
              onClick={() => void submit()}
              aria-label="Send message"
              data-testid="exec-button"
              className="text-muted-foreground hover:text-foreground size-control min-h-9 min-w-9 flex-none disabled:pointer-events-none disabled:opacity-40"
            >
              ↵
            </button>
          </div>
          {controls || modelEffort ? (
            <div className="text-muted-foreground gap-sm text-caption flex min-w-0 items-center font-mono">
              {controls}
              {modelEffort ? (
                <p className="min-w-0 truncate" data-testid="composer-model-effort">
                  model: {modelEffort.model ?? 'default'} · effort:{' '}
                  {modelEffort.effort ?? 'default'}
                </p>
              ) : null}
            </div>
          ) : null}
          {/* sr-only is absolutely positioned. The bar is its positioned ancestor, so it cannot grow the page. */}
          <span role="status" className="sr-only">
            {sending ? 'Sending' : ''}
          </span>
        </div>
      </div>
    </div>
  );
}
