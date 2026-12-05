import type { ReactNode } from 'react';
import { DotfilesRefresh } from '@/features/dotfiles/DotfilesRefresh';
import { HITLCard } from '@/features/hitl';
import { MainLoops, useLiveMainLoopCount } from '@/features/tasks/TaskLoops';
import { PanelBoundary } from '@/shell/PanelBoundary';
import { useConnection } from '@/shell/ConnectionBanner';
import { mainInputLock } from './mainProvider';
import { MainThreadHeader } from './MainThreadHeader';
import { ChatControls } from './ProviderChoice';
import { SessionRequests } from './SessionRequests';
import { SLASH_COMMANDS } from './slashCommand';
import { ThreadBody } from './ThreadBody';
import { useMainProvider } from './useMainProvider';
import { useModelEffortCommands } from './useModelEffortCommands';
import { MAIN_THREAD, useThread } from './useThread';

export interface ChatPageProps {
  /** The approval request named by `?hitl=`, shown at the end of the thread with the other requests. */
  hitlId?: string;
  /** The native identity strip for the main session, supplied by the sessions slice. */
  renderIdentity?: (sessionId: string) => ReactNode;
  /** Text to put in the composer once, unsent. */
  prefill?: string;
  /** Called once the composer has taken `prefill`, so the caller can clear it. */
  onPrefillUsed?: () => void;
  /** Suggestions shown while the thread is empty. */
  starters?: ReactNode;
}

/**
 * The main thread: header, conversation (ending with any pending requests) and the composer. A
 * locked main input (a provider switch) closes the composer and says why.
 */
export function ChatPage({
  hitlId,
  renderIdentity,
  prefill,
  onPrefillUsed,
  starters
}: ChatPageProps) {
  const chat = useThread(MAIN_THREAD);
  const offline = useConnection().status === 'offline';
  const { info } = chat;
  // A send, a stop or an unread thread holds the provider selection as well as offline does.
  const provider = useMainProvider(
    info,
    offline || chat.sendPending || chat.stopping || !chat.loaded
  );
  const inputLock = mainInputLock(info, provider);
  const sessionId = info?.session_id ?? null;

  // `/model` and `/effort` are local commands: neither ever becomes a chat message. Their own
  // output replaces any earlier one; an ordinary send clears it, so a stale notice cannot linger
  // under a new reply.
  const { commandNotice, intercept } = useModelEffortCommands(
    chat.sessionId,
    chat.native,
    chat.draftKey
  );

  const liveLoops = useLiveMainLoopCount();

  return (
    <div className="flex h-full min-h-0 flex-col" data-testid="main-thread">
      {/* The chat has no visible title; a screen reader still gets the page's heading. */}
      <h1 className="sr-only">Mainloop chat</h1>
      {info ? (
        <MainThreadHeader
          info={info}
          offline={offline}
          onStop={chat.stop}
          stopping={chat.stopping}
          renderIdentity={renderIdentity}
          provider={provider}
          loops={{ live: liveLoops, list: <MainLoops offline={offline} /> }}
          dotfiles={sessionId ? <DotfilesRefresh sessionId={sessionId} /> : null}
        />
      ) : null}
      <ThreadBody
        thread={chat}
        offline={offline}
        label="main thread"
        defaultsRole="main"
        closedReason={inputLock}
        closedPlaceholder="Main input is locked"
        // The prefill waits until the thread has loaded.
        prefill={chat.loaded ? prefill : undefined}
        onPrefillUsed={onPrefillUsed}
        starters={starters}
        allowImages
        allowFiles
        onSend={intercept}
        commandNotice={commandNotice}
        commands={SLASH_COMMANDS}
        controls={info ? <ChatControls info={info} provider={provider} /> : undefined}
        requests={
          <PanelBoundary name="Requests">
            {hitlId ? (
              <div className="border-border mx-md border">
                <HITLCard requestId={hitlId} />
              </div>
            ) : null}
            {sessionId ? <SessionRequests sessionId={sessionId} skip={[hitlId]} /> : null}
          </PanelBoundary>
        }
      />
    </div>
  );
}
