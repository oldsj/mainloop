import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { loadDraft, saveDraft } from './drafts';
import { Composer } from './Composer';
import type { SlashCommandSpec } from './slashCommand';

afterEach(() => sessionStorage.clear());

function setup(props: Partial<React.ComponentProps<typeof Composer>> = {}) {
  const onSend = vi.fn().mockResolvedValue(true);
  const view = render(
    <Composer draftKey="c1" busy={false} offline={false} onSend={onSend} {...props} />
  );
  return { onSend, ...view };
}

const input = () => screen.getByTestId('command-input') as HTMLTextAreaElement;

/** A pasted or dropped file clipboard items reference by `getAsFile`. */
function imageFile(name = 'pixel.png', type = 'image/png', bytes = [1, 2, 3, 4]) {
  return new File([new Uint8Array(bytes)], name, { type });
}

/** A fake `DataTransferItem` for a pasted file: jsdom has no real clipboard support. */
function fileClipboardItem(file: File) {
  return { kind: 'file', type: file.type, getAsFile: () => file };
}

describe('Composer', () => {
  it('sends on Enter, trimmed, and clears the box', async () => {
    const { onSend } = setup();
    await userEvent.type(input(), '  hello  {Enter}');
    await waitFor(() => expect(onSend).toHaveBeenCalledWith('hello'));
    expect(input().value).toBe('');
  });

  it('adds a line on Shift+Enter', async () => {
    const { onSend } = setup();
    await userEvent.type(input(), 'a{Shift>}{Enter}{/Shift}b');
    expect(input().value).toBe('a\nb');
    expect(onSend).not.toHaveBeenCalled();
  });

  it('does not send while an IME composition is open', () => {
    const { onSend } = setup();
    fireEvent.change(input(), { target: { value: 'にほん' } });
    fireEvent.keyDown(input(), { key: 'Enter', isComposing: true });
    expect(onSend).not.toHaveBeenCalled();
  });

  it('says what the box is for, and offers slash commands only where it has them', () => {
    const { unmount } = setup();
    expect(input()).toHaveAttribute('placeholder', 'Message');
    unmount();
    setup({ commands: [{ name: 'model', summary: 'Set the model' }] as SlashCommandSpec[] });
    expect(input()).toHaveAttribute('placeholder', 'Message, or / for commands');
  });

  it('is one box with a prompt mark and a named send key, with no terminal wording', () => {
    setup();
    const send = screen.getByRole('button', { name: 'Send message' });
    expect(send).toHaveTextContent('↵');
    expect(send.parentElement).toContainElement(input());
    expect(send.parentElement).toHaveTextContent('❯');
    expect(screen.queryByText('EXEC')).toBeNull();
    expect(screen.queryByText('$')).toBeNull();
  });

  it('puts the session controls and the model line on one row below the box', () => {
    setup({
      controls: <button type="button">Claude · sonnet-5-5</button>,
      modelEffort: { model: null, effort: null }
    });
    const row = screen.getByTestId('composer-model-effort').parentElement;
    expect(row).toContainElement(screen.getByRole('button', { name: 'Claude · sonnet-5-5' }));
    // The row comes after the input in the document, as in the live view.
    expect(
      input().compareDocumentPosition(row as Node) & Node.DOCUMENT_POSITION_FOLLOWING
    ).toBeTruthy();
  });

  it('sends from the send button, which is empty-disabled', async () => {
    const { onSend } = setup();
    expect(screen.getByTestId('exec-button')).toBeDisabled();
    await userEvent.type(input(), 'go');
    await userEvent.click(screen.getByTestId('exec-button'));
    await waitFor(() => expect(onSend).toHaveBeenCalledWith('go'));
  });

  it('puts the text back when the send is not accepted', async () => {
    const { onSend } = setup();
    onSend.mockResolvedValue(false);
    await userEvent.type(input(), 'keep me{Enter}');
    await waitFor(() => expect(input().value).toBe('keep me'));
  });

  it('keeps the stored draft until the caller clears it', async () => {
    const { onSend } = setup();
    await userEvent.type(input(), 'draft');
    expect(loadDraft('c1')).toBe('draft');
    await userEvent.keyboard('{Enter}');
    await waitFor(() => expect(onSend).toHaveBeenCalled());
    expect(loadDraft('c1')).toBe('draft');
  });

  it('restores the draft of its conversation', () => {
    saveDraft('c1', 'earlier');
    setup();
    expect(input().value).toBe('earlier');
  });

  it('shows another conversation its own draft', () => {
    saveDraft('c1', 'one');
    saveDraft('c2', 'two');
    const { rerender, onSend } = setup();
    expect(input().value).toBe('one');
    rerender(<Composer draftKey="c2" busy={false} offline={false} onSend={onSend} />);
    expect(input().value).toBe('two');
  });

  it('locks while busy, with the reason in the placeholder', () => {
    setup({ busy: true });
    expect(input()).toBeDisabled();
    expect(input()).toHaveAttribute('placeholder', 'Working…');
    expect(screen.getByTestId('exec-button')).toBeDisabled();
  });

  it('keeps the draft and locks while the backend is unreachable', () => {
    saveDraft('c1', 'unsent');
    setup({ offline: true });
    expect(input()).toBeDisabled();
    expect(input()).toHaveAttribute('placeholder', 'Backend unreachable…');
    expect(input().value).toBe('unsent');
  });

  it('refocuses when it unlocks and focus has nowhere else', () => {
    const { rerender, onSend } = setup({ busy: true });
    rerender(<Composer draftKey="c1" busy={false} offline={false} onSend={onSend} />);
    expect(input()).toHaveFocus();
  });

  it('leaves focus alone when the owner moved it', () => {
    const { rerender, onSend } = setup({ busy: true });
    const other = document.createElement('button');
    document.body.append(other);
    other.focus();
    rerender(<Composer draftKey="c1" busy={false} offline={false} onSend={onSend} />);
    expect(other).toHaveFocus();
    other.remove();
  });

  it('contains its screen-reader status in a positioned box', () => {
    setup();
    // sr-only is position:absolute. Without a positioned ancestor it sizes the page to itself.
    const status = screen.getByRole('status');
    expect(status.closest('[data-testid="input-bar"]')).toHaveClass('relative');
  });
});

// "move" diverges from "model" at its third letter, so a query can match both, only one, or
// neither, without one name ever being a prefix of the other.
const COMMANDS: SlashCommandSpec[] = [
  { name: 'model', summary: 'Switch the main model provider' },
  { name: 'move', summary: 'Move the conversation' }
];

const menu = () => screen.queryByTestId('slash-command-menu');
const option = (name: string) => screen.getByTestId(`slash-command-option-${name}`);

describe('Composer slash command autosuggest', () => {
  it('stays closed with no commands registered, even while typing a slash', async () => {
    setup();
    await userEvent.type(input(), '/model');
    expect(menu()).toBeNull();
  });

  it('opens on a leading slash, listing every command', async () => {
    setup({ commands: COMMANDS });
    await userEvent.type(input(), '/');
    expect(menu()).not.toBeNull();
    expect(option('model')).toBeInTheDocument();
    expect(option('move')).toBeInTheDocument();
  });

  it('narrows to commands whose name starts with what was typed, case-insensitively', async () => {
    setup({ commands: COMMANDS });
    await userEvent.type(input(), '/Mo');
    expect(option('model')).toBeInTheDocument();
    expect(option('move')).toBeInTheDocument();
  });

  it('narrows to a single match once enough of the name is typed', async () => {
    setup({ commands: COMMANDS });
    await userEvent.type(input(), '/Mod');
    expect(option('model')).toBeInTheDocument();
    expect(screen.queryByTestId('slash-command-option-move')).toBeNull();
  });

  it('closes once the caret moves past the command name into its arguments', async () => {
    setup({ commands: COMMANDS });
    await userEvent.type(input(), '/model more text');
    expect(menu()).toBeNull();
  });

  it('closes on ordinary text that does not start with a slash', async () => {
    setup({ commands: COMMANDS });
    await userEvent.type(input(), 'hello /model');
    expect(menu()).toBeNull();
  });

  it('highlights the first match by default and moves it with Up/Down, wrapping both ways', async () => {
    setup({ commands: COMMANDS });
    await userEvent.type(input(), '/mo');
    expect(option('model')).toHaveAttribute('aria-selected', 'true');
    expect(option('move')).toHaveAttribute('aria-selected', 'false');

    await userEvent.keyboard('{ArrowDown}');
    expect(option('move')).toHaveAttribute('aria-selected', 'true');
    expect(option('model')).toHaveAttribute('aria-selected', 'false');

    await userEvent.keyboard('{ArrowDown}');
    expect(option('model')).toHaveAttribute('aria-selected', 'true');

    await userEvent.keyboard('{ArrowUp}');
    expect(option('move')).toHaveAttribute('aria-selected', 'true');
  });

  it('Tab accepts the highlighted command, inserting it with a trailing space and closing the menu', async () => {
    const { onSend } = setup({ commands: COMMANDS });
    await userEvent.type(input(), '/mo');
    await userEvent.keyboard('{ArrowDown}'); // highlight "move"
    await userEvent.keyboard('{Tab}');
    expect(input().value).toBe('/move ');
    expect(menu()).toBeNull();
    expect(onSend).not.toHaveBeenCalled();
    // The caret lands right after the inserted space, so typing continues the arguments.
    await userEvent.type(input(), 'x');
    expect(input().value).toBe('/move x');
  });

  it('Enter accepts the highlighted command instead of sending, while the name is not yet exact', async () => {
    const { onSend } = setup({ commands: COMMANDS });
    await userEvent.type(input(), '/mo{Enter}');
    expect(input().value).toBe('/model ');
    expect(menu()).toBeNull();
    expect(onSend).not.toHaveBeenCalled();
  });

  it('Enter sends once the typed name is already an exact command, instead of re-accepting it', async () => {
    const { onSend } = setup({ commands: COMMANDS });
    await userEvent.type(input(), '/model{Enter}');
    await waitFor(() => expect(onSend).toHaveBeenCalledWith('/model'));
    expect(input().value).toBe('');
  });

  it('Escape closes the menu without changing the text, and typing more reopens it', async () => {
    setup({ commands: COMMANDS });
    await userEvent.type(input(), '/mo');
    await userEvent.keyboard('{Escape}');
    expect(menu()).toBeNull();
    expect(input().value).toBe('/mo');

    await userEvent.type(input(), 'd');
    expect(menu()).not.toBeNull();
  });

  it('accepts a command on a mouse click without losing focus', async () => {
    setup({ commands: COMMANDS });
    await userEvent.type(input(), '/mo');
    await userEvent.click(option('move'));
    expect(input().value).toBe('/move ');
    expect(input()).toHaveFocus();
    expect(menu()).toBeNull();
  });

  it('leaves ordinary typing and Enter-to-send unaffected when commands are registered', async () => {
    const { onSend } = setup({ commands: COMMANDS });
    await userEvent.type(input(), 'just a normal message{Enter}');
    await waitFor(() => expect(onSend).toHaveBeenCalledWith('just a normal message'));
    expect(input().value).toBe('');
  });
});

describe('Composer prefill', () => {
  const PREFILL = 'Start a task in acme/widgets: ';

  it('fills the box once, unsent, with the caret at the end, and reports it taken', async () => {
    const onPrefillUsed = vi.fn();
    const { onSend } = setup({ prefill: PREFILL, onPrefillUsed });
    await waitFor(() => expect(input().value).toBe(PREFILL));
    expect(onSend).not.toHaveBeenCalled();
    expect(onPrefillUsed).toHaveBeenCalledTimes(1);
    expect(document.activeElement).toBe(input());
    expect(input().selectionStart).toBe(PREFILL.length);
    expect(loadDraft('c1')).toBe(PREFILL);
  });

  it('keeps the owner’s existing text after the prefill', async () => {
    saveDraft('c1', 'half a thought');
    setup({ prefill: PREFILL });
    await waitFor(() => expect(input().value).toBe(PREFILL + 'half a thought'));
  });

  it('does not stack the prefill on a draft that already starts with it', async () => {
    saveDraft('c1', PREFILL + 'half a thought');
    const onPrefillUsed = vi.fn();
    setup({ prefill: PREFILL, onPrefillUsed });
    await waitFor(() => expect(onPrefillUsed).toHaveBeenCalledTimes(1));
    expect(input().value).toBe(PREFILL + 'half a thought');
  });

  it('does not refill when the caller re-renders with the same prefill', async () => {
    const onPrefillUsed = vi.fn();
    const { rerender } = render(
      <Composer
        draftKey="c1"
        busy={false}
        offline={false}
        onSend={vi.fn()}
        prefill={PREFILL}
        onPrefillUsed={onPrefillUsed}
      />
    );
    await userEvent.type(input(), 'more');
    rerender(
      <Composer
        draftKey="c1"
        busy={false}
        offline={false}
        onSend={vi.fn()}
        prefill={PREFILL}
        onPrefillUsed={() => onPrefillUsed()}
      />
    );
    expect(input().value).toBe(PREFILL + 'more');
    expect(onPrefillUsed).toHaveBeenCalledTimes(1);
  });
});

describe('Composer prefill when the conversation arrives later', () => {
  const PREFILL = 'Start a task in acme/widgets: ';

  it('keeps the prefill when the main thread gets its conversation id after the prefill', async () => {
    const props = { busy: false, offline: false, onSend: vi.fn() };
    const { rerender } = render(<Composer draftKey="new" prefill={PREFILL} {...props} />);
    await waitFor(() => expect(input().value).toBe(PREFILL));

    rerender(<Composer draftKey="conv-1" prefill={PREFILL} {...props} />);

    expect(input().value).toBe(PREFILL);
    expect(loadDraft('conv-1')).toBe(PREFILL);
    expect(loadDraft('new')).toBe('');
    expect(props.onSend).not.toHaveBeenCalled();
  });

  it('keeps text typed before the conversation existed, and does not overwrite a stored draft', async () => {
    saveDraft('conv-1', 'already here');
    const props = { busy: false, offline: false, onSend: vi.fn() };
    const { rerender } = render(<Composer draftKey="new" {...props} />);
    await userEvent.type(input(), 'typed early');

    rerender(<Composer draftKey="conv-1" {...props} />);

    expect(input().value).toBe('typed earlyalready here');
    expect(loadDraft('conv-1')).toBe('typed earlyalready here');
  });
});

describe('Composer pasted images', () => {
  it('shows a thumbnail for a pasted image and attaches it when sent', async () => {
    const { onSend } = setup({ allowImages: true });
    const file = imageFile();
    fireEvent.paste(input(), { clipboardData: { items: [fileClipboardItem(file)] } });

    const thumbnail = await screen.findByTestId('composer-image-thumbnail');
    expect(thumbnail).toHaveAttribute('src', expect.stringContaining('data:image/png;base64,'));
    expect(screen.getByTestId('exec-button')).not.toBeDisabled();

    await userEvent.type(input(), 'what is this?');
    await userEvent.click(screen.getByTestId('exec-button'));

    await waitFor(() =>
      expect(onSend).toHaveBeenCalledWith('what is this?', [
        { mediaType: 'image/png', data: expect.any(String) }
      ])
    );
    expect(screen.queryByTestId('composer-image-thumbnail')).not.toBeInTheDocument();
  });

  it('sends an image with no caption', async () => {
    const { onSend } = setup({ allowImages: true });
    fireEvent.paste(input(), { clipboardData: { items: [fileClipboardItem(imageFile())] } });
    await screen.findByTestId('composer-image-thumbnail');

    expect(screen.getByTestId('exec-button')).not.toBeDisabled();
    await userEvent.click(screen.getByTestId('exec-button'));

    await waitFor(() =>
      expect(onSend).toHaveBeenCalledWith('', [
        { mediaType: 'image/png', data: expect.any(String) }
      ])
    );
  });

  it('removes a pending image with its remove button, before send', async () => {
    const { onSend } = setup({ allowImages: true });
    fireEvent.paste(input(), { clipboardData: { items: [fileClipboardItem(imageFile())] } });
    await screen.findByTestId('composer-image-thumbnail');

    await userEvent.click(screen.getByTestId('composer-image-remove'));
    expect(screen.queryByTestId('composer-image-thumbnail')).not.toBeInTheDocument();
    expect(screen.getByTestId('exec-button')).toBeDisabled();
    expect(onSend).not.toHaveBeenCalled();
  });

  it('ignores a pasted image when the composer does not allow images', () => {
    setup({ allowImages: false });
    fireEvent.paste(input(), { clipboardData: { items: [fileClipboardItem(imageFile())] } });
    expect(screen.queryByTestId('composer-image-thumbnail')).not.toBeInTheDocument();
  });

  it('refuses an unsupported image format with an inline error', async () => {
    setup({ allowImages: true });
    const svg = imageFile('pic.svg', 'image/svg+xml');
    fireEvent.paste(input(), { clipboardData: { items: [fileClipboardItem(svg)] } });

    await screen.findByTestId('composer-image-error');
    expect(screen.queryByTestId('composer-image-thumbnail')).not.toBeInTheDocument();
  });

  it('refuses an image over the size cap with an inline error', async () => {
    setup({ allowImages: true });
    const big = imageFile('big.png', 'image/png', new Array(5 * 1024 * 1024 + 1).fill(0));
    fireEvent.paste(input(), { clipboardData: { items: [fileClipboardItem(big)] } });

    await screen.findByTestId('composer-image-error');
    expect(screen.queryByTestId('composer-image-thumbnail')).not.toBeInTheDocument();
  });

  it('attaches a dropped image the same way as a pasted one', async () => {
    const { onSend } = setup({ allowImages: true });
    const file = imageFile();
    fireEvent.drop(screen.getByTestId('input-bar'), { dataTransfer: { files: [file] } });

    await screen.findByTestId('composer-image-thumbnail');
    await userEvent.click(screen.getByTestId('exec-button'));
    await waitFor(() =>
      expect(onSend).toHaveBeenCalledWith('', [
        { mediaType: 'image/png', data: expect.any(String) }
      ])
    );
  });

  it('puts the image back when the send is not accepted', async () => {
    const { onSend } = setup({ allowImages: true });
    onSend.mockResolvedValue(false);
    fireEvent.paste(input(), { clipboardData: { items: [fileClipboardItem(imageFile())] } });
    await screen.findByTestId('composer-image-thumbnail');

    await userEvent.click(screen.getByTestId('exec-button'));
    await waitFor(() => expect(onSend).toHaveBeenCalled());
    expect(await screen.findByTestId('composer-image-thumbnail')).toBeInTheDocument();
  });
});

describe('Composer attached files', () => {
  const doc = (name = 'sales.csv', type = 'text/csv', bytes = [105, 116, 101, 109]) =>
    new File([new Uint8Array(bytes)], name, { type });
  const picker = () => screen.getByTestId('composer-file-input') as HTMLInputElement;

  it('offers no attach button unless the thread takes files', () => {
    setup();
    expect(screen.queryByTestId('composer-attach')).not.toBeInTheDocument();
    expect(screen.queryByTestId('composer-file-input')).not.toBeInTheDocument();
  });

  it('shows a picked file as a chip and sends it with the text', async () => {
    const { onSend } = setup({ allowFiles: true });
    await userEvent.upload(picker(), doc());

    expect(await screen.findByTestId('composer-file')).toHaveTextContent('sales.csv');
    await userEvent.type(input(), 'totals?');
    await userEvent.click(screen.getByTestId('exec-button'));

    await waitFor(() =>
      expect(onSend).toHaveBeenCalledWith('totals?', undefined, [
        { name: 'sales.csv', mediaType: 'text/csv', data: expect.any(String), sizeBytes: 4 }
      ])
    );
    expect(screen.queryByTestId('composer-file')).not.toBeInTheDocument();
  });

  it('sends a file with no caption, and types a CSV by its extension', async () => {
    const { onSend } = setup({ allowFiles: true });
    await userEvent.upload(picker(), doc('sales.csv', ''));
    await screen.findByTestId('composer-file');
    expect(screen.getByTestId('exec-button')).not.toBeDisabled();
    await userEvent.click(screen.getByTestId('exec-button'));
    await waitFor(() =>
      expect(onSend).toHaveBeenCalledWith('', undefined, [
        expect.objectContaining({ mediaType: 'text/csv' })
      ])
    );
  });

  it('removes a pending file before send', async () => {
    const { onSend } = setup({ allowFiles: true });
    fireEvent.change(picker(), { target: { files: [doc()] } });
    await screen.findByTestId('composer-file');
    await userEvent.click(screen.getByTestId('composer-file-remove'));
    expect(screen.queryByTestId('composer-file')).not.toBeInTheDocument();
    expect(screen.getByTestId('exec-button')).toBeDisabled();
    expect(onSend).not.toHaveBeenCalled();
  });

  it('refuses a file type the chat does not take, and an oversize or empty one', async () => {
    setup({ allowFiles: true });
    fireEvent.change(picker(), { target: { files: [doc('run.sh', 'application/x-sh')] } });
    expect(await screen.findByTestId('composer-file-error')).toHaveTextContent('Files must be');
    expect(screen.queryByTestId('composer-file')).not.toBeInTheDocument();

    const big = doc('big.txt', 'text/plain', new Array(10 * 1024 * 1024 + 1).fill(97));
    fireEvent.change(picker(), { target: { files: [big] } });
    expect(await screen.findByTestId('composer-file-error')).toHaveTextContent('up to 10MB');

    fireEvent.change(picker(), { target: { files: [doc('empty.txt', 'text/plain', [])] } });
    expect(await screen.findByTestId('composer-file-error')).toBeInTheDocument();
    expect(screen.queryByTestId('composer-file')).not.toBeInTheDocument();
  });

  it('holds at most five files', async () => {
    setup({ allowFiles: true });
    const six = Array.from({ length: 6 }, (_, i) => doc(`f${i}.txt`, 'text/plain'));
    fireEvent.change(picker(), { target: { files: six } });
    await waitFor(() => expect(screen.getAllByTestId('composer-file')).toHaveLength(5));
    expect(screen.getByTestId('composer-file-error')).toHaveTextContent('Up to 5 files');
  });

  it('attaches a dropped document, and an image alongside it goes to the image strip', async () => {
    const { onSend } = setup({ allowFiles: true, allowImages: true });
    fireEvent.drop(screen.getByTestId('input-bar'), {
      dataTransfer: { files: [doc('menu.pdf', 'application/pdf'), imageFile()] }
    });
    await screen.findByTestId('composer-file');
    await screen.findByTestId('composer-image-thumbnail');
    await userEvent.click(screen.getByTestId('exec-button'));
    await waitFor(() =>
      expect(onSend).toHaveBeenCalledWith(
        '',
        [{ mediaType: 'image/png', data: expect.any(String) }],
        [expect.objectContaining({ name: 'menu.pdf', mediaType: 'application/pdf' })]
      )
    );
  });

  it('puts the file back when the send is not accepted', async () => {
    const { onSend } = setup({ allowFiles: true });
    onSend.mockResolvedValue(false);
    fireEvent.change(picker(), { target: { files: [doc()] } });
    await screen.findByTestId('composer-file');
    await userEvent.click(screen.getByTestId('exec-button'));
    await waitFor(() => expect(onSend).toHaveBeenCalled());
    expect(await screen.findByTestId('composer-file')).toBeInTheDocument();
  });
});
