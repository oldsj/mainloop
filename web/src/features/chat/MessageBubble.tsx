import { Markdown } from '@/components/markdown/markdown';
import { cn } from '@/components/ui/cn';
import { agentLabel } from '@/lib/agentLabel';
import type { Message } from '@/lib/contract';
import type { DeliveryNotice as Notice } from '@/lib/delivery';
import { messageTime } from '@/lib/time';
import { parseChildReport } from './childReport';
import { DeliveryNotice } from './DeliveryNotice';
import { imageDataUrl } from './imageLimits';
import { MessageFiles } from './MessageFiles';

export const STOPPED_NOTE = 'This turn was stopped before it finished.';

export interface MessageBubbleProps {
  message: Message;
  /** Where the message was written, shown in the prompt: `user@main$`. */
  context?: string;
  agentKind?: 'claude' | 'codex' | null;
  /** The message was not delivered, or its delivery is unconfirmed. */
  notice?: Notice;
  /** Mainloop wrote it on the owner's behalf (a delegated brief): collapsed, not "You". */
  assignment?: boolean;
  retryDisabled?: boolean;
  onRetry?: (message: Message) => void;
}

/** One message. A child's report is labelled as the child's, not as something the owner said. */
export function MessageBubble({
  message,
  context = 'main',
  agentKind,
  notice,
  assignment = false,
  retryDisabled,
  onRetry
}: MessageBubbleProps) {
  const isUser = message.role === 'user';
  const stopped = !isUser && message.content.endsWith(STOPPED_NOTE);
  const content = stopped
    ? message.content.slice(0, -STOPPED_NOTE.length).trimEnd()
    : message.content;
  const report = isUser ? parseChildReport(message.content) : null;
  const writer = message.provider ?? agentKind;
  const author = `${isUser ? 'user' : agentLabel(writer)}@${context}$`;
  // Queued behind the turn in flight: not sent to the agent yet, so the bubble itself must not
  // look like a delivered message, not just the notice below it.
  const queued = notice?.state === 'queued';

  if (isUser && assignment && !report) {
    return (
      <article
        aria-label={`Assignment from Mainloop, ${messageTime(message.created_at)}${queued ? ', queued' : ''}`}
        data-queued={queued ? 'true' : undefined}
        className={cn(
          'px-md py-sm border-border w-full border-l-2 bg-transparent',
          queued && 'border-dashed'
        )}
      >
        <details data-testid="assignment-block">
          <summary className="text-muted-foreground min-h-control text-caption cursor-pointer">
            Assignment from Mainloop · {messageTime(message.created_at)}
          </summary>
          <div className="mt-xs min-w-0">
            <Markdown className="text-foreground text-body">{content}</Markdown>
          </div>
        </details>
        {notice ? (
          <DeliveryNotice
            notice={notice}
            retryDisabled={retryDisabled}
            onRetry={onRetry ? () => onRetry(message) : undefined}
          />
        ) : null}
      </article>
    );
  }

  return (
    <article
      aria-label={`${report ? `${report.title} · ${report.outcome}` : isUser ? 'You' : agentLabel(writer)}, ${messageTime(message.created_at)}${queued ? ', queued' : ''}`}
      data-testid={report ? 'child-report' : undefined}
      data-queued={queued ? 'true' : undefined}
      className={cn(
        'px-md py-sm w-full border-l-2',
        report ? 'border-term-fg-muted bg-card' : 'border-border',
        !report && !isUser ? 'bg-card' : 'bg-transparent',
        // Not yet sent: a dashed edge and muted text. The bubble is not faded with opacity, which
        // took its text below the contrast the theme guarantees.
        queued && 'border-dashed'
      )}
    >
      <div className="gap-xs flex flex-col">
        <span
          className={cn(
            'text-caption shrink-0',
            report ? 'text-muted-foreground' : isUser ? 'text-term-accent-alt' : 'text-term-accent'
          )}
        >
          {report ? (
            <>
              {report.title} · {report.outcome}
            </>
          ) : (
            <>
              {author}
              {stopped ? <span className="text-term-yellow"> · stopped</span> : null}
            </>
          )}
        </span>
        <div className="min-w-0 flex-1">
          <Markdown
            className={cn('text-body', queued ? 'text-muted-foreground' : 'text-foreground')}
          >
            {report ? report.body : content}
          </Markdown>
          {message.images && message.images.length > 0 ? (
            <div className="gap-xs mt-sm flex flex-wrap" data-testid="message-images">
              {message.images.map((image) => (
                <img
                  key={image.id}
                  src={imageDataUrl({ mediaType: image.media_type, data: image.data })}
                  alt=""
                  className="border-border size-24 border object-cover"
                  data-testid="message-image"
                />
              ))}
            </div>
          ) : null}
          <MessageFiles message={message} />
          {stopped ? (
            <p className="mt-sm text-muted-foreground text-body" data-testid="turn-stopped-note">
              {STOPPED_NOTE}
            </p>
          ) : null}
          {notice ? (
            <DeliveryNotice
              notice={notice}
              retryDisabled={retryDisabled}
              onRetry={onRetry ? () => onRetry(message) : undefined}
            />
          ) : null}
          <time
            dateTime={message.created_at}
            className="text-muted-foreground mt-xs text-caption block"
          >
            {messageTime(message.created_at)}
          </time>
        </div>
      </div>
    </article>
  );
}
