import { useQueryClient } from '@tanstack/react-query';
import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { $api, fetchClient, keys, SendError } from '@/api';
import type { Message, NativeDelivery } from '@/lib/contract';
import { deliveryNotices } from '@/lib/delivery';
import { createSendGuard, retryMessage } from '@/lib/messageSend';
import { uuidV4 } from '@/lib/uuid';
import { clearDraft, NEW_CONVERSATION, sessionDraftKey } from './drafts';
import type { PendingFile } from './fileLimits';
import type { PendingImage } from './imageLimits';
import { refusalCode, sendRefusalNotice } from './mainProvider';
import type { NativeSessionInfo } from './types';

/** While a turn is in flight the thread is re-read this often, as a fallback to `session:message`. */
export const POLL_MS = 2000;
/**
 * How long polling lasts, counted from when the turn is first seen in flight. After that only
 * SSE and a manual refresh update the thread.
 */
export const POLL_WINDOW_MS = 6 * 60 * 1000;

const BACK_IN_BOX = ' Your message is back in the box.';
/** A send whose reply was lost, after the thread shows the message was recorded. */
export const LOST_REPLY_RECORDED =
  'Mainloop did not reply, but it recorded your message. Check the conversation before you send it again.';
const LOST_REPLY_UNCONFIRMED =
  ' Mainloop could not confirm whether it was recorded. Check the conversation before you send it again.';

const isClientError = (status: number) => status >= 400 && status < 500;

/** The server's reason in an error body (`{"detail": "..."}`), when it has one. */
function errorDetail(error: unknown): string | null {
  if (error && typeof error === 'object' && 'detail' in error) {
    const detail = (error as { detail?: unknown }).detail;
    if (typeof detail === 'string' && detail) return detail;
  }
  return null;
}

/**
 * The words for a send the backend did not accept. A 4xx refusal shows the server's reason, as does
 * a send with no reply at all; a 5xx keeps the generic line.
 */
export function sendErrorText(error: unknown, restored: boolean): string {
  const suffix = restored ? BACK_IN_BOX : '';
  const code = refusalCode(error);
  if (code && error instanceof SendError && error.status === 409)
    return `${sendRefusalNotice(code)}${suffix}`;
  if (
    error instanceof SendError &&
    error.message &&
    (error.status === 0 || isClientError(error.status))
  )
    return `${capDetail(error.message)}${suffix}`;
  return `Could not send the message.${suffix}`;
}

const DETAIL_MAX = 300;

/** Keeps a server-supplied reason to one readable line or two. */
function capDetail(detail: string): string {
  return detail.length > DETAIL_MAX ? `${detail.slice(0, DETAIL_MAX - 1)}…` : detail;
}

/** A send that got no reply at all: the backend may still have recorded it. */
function isLostReply(error: unknown): boolean {
  return error instanceof SendError && error.status === 0;
}

/** Which thread a hook reads and sends to: the main session's, or one session's conversation. */
export type ThreadSource = { kind: 'main' } | { kind: 'session'; sessionId: string };

export const MAIN_THREAD: ThreadSource = { kind: 'main' };

/**
 * The poll interval while a turn is in flight. The window is taken once per delivery, when the
 * turn is first seen, so it cannot be a countdown: the callers run it on every render.
 */
export function createTurnPoll() {
  let delivery: string | null = null;
  let deadline = 0;
  let polling = false;
  return {
    /** True while the window of the turn in flight is still open. */
    get polling() {
      return polling;
    },
    interval(native: Pick<NativeSessionInfo, 'turn_in_flight' | 'deliveries'> | null | undefined) {
      if (native?.turn_in_flight !== true) {
        delivery = null;
        polling = false;
        return false;
      }
      const id = native.deliveries.at(-1)?.message_id ?? '';
      if (delivery !== id) {
        delivery = id;
        deadline = Date.now() + POLL_WINDOW_MS;
      }
      polling = Date.now() < deadline;
      return polling ? POLL_MS : false;
    }
  };
}

interface Optimistic {
  message: Message;
  /** Set once the backend recorded it; the bubble goes away when the server list shows that id. */
  acceptedId?: string;
}

/**
 * One thread's data and actions: the thread state and its conversation (kept fresh by SSE, and
 * polled while a turn is in flight), sending with an optimistic bubble, retry and stop. The main
 * thread and a session's conversation differ only in what they read and where they send.
 */
export function useThread(source: ThreadSource) {
  const queryClient = useQueryClient();
  const isMain = source.kind === 'main';
  const sessionId = source.kind === 'session' ? source.sessionId : '';
  const [turn] = useState(createTurnPoll);

  // Only the source's own read is enabled. TanStack also calls the interval of a disabled query, so
  // the idle one must not touch the shared turn window: it returns before reaching `turn`.
  const mainThread = $api.useQuery('get', '/main-thread', undefined, {
    enabled: isMain,
    refetchInterval: (query) => (isMain ? turn.interval(query.state.data?.native) : false)
  });
  const sessionNative = $api.useQuery(
    'get',
    '/sessions/{session_id}/native',
    { params: { path: { session_id: sessionId } } },
    {
      enabled: !isMain,
      refetchInterval: (query) => (isMain ? false : turn.interval(query.state.data))
    }
  );
  const thread = isMain ? mainThread : sessionNative;
  const info = isMain ? mainThread.data : undefined;
  const native = isMain ? info?.native : sessionNative.data;
  const conversationId = info?.conversation_id ?? null;
  const threadSessionId = isMain ? (info?.session_id ?? null) : sessionId;

  const mainConversation = $api.useQuery(
    'get',
    '/conversations/{conversation_id}',
    { params: { path: { conversation_id: conversationId ?? '' } } },
    {
      enabled: isMain && conversationId !== null,
      refetchInterval: () => (turn.polling ? POLL_MS : false)
    }
  );
  const sessionConversation = $api.useQuery(
    'get',
    '/sessions/{session_id}/conversation',
    { params: { path: { session_id: sessionId } } },
    { enabled: !isMain, refetchInterval: () => (turn.polling ? POLL_MS : false) }
  );
  const conversation = isMain ? mainConversation : sessionConversation;
  const conversationEnabled = isMain ? conversationId !== null : true;

  const draftKey = isMain ? (conversationId ?? NEW_CONVERSATION) : sessionDraftKey(sessionId);
  // A session's messages are labelled with the session's title, which its conversation read carries.
  const context = isMain ? 'main' : sessionConversation.data?.session.title || 'session';

  const [optimistic, setOptimistic] = useState<Optimistic[]>([]);
  const [sendPending, setSendPending] = useState(false);
  const [sendError, setSendError] = useState<string | null>(null);
  const guard = useMemo(() => createSendGuard(setSendPending), []);
  const sequence = useRef(0);
  const mainChat = $api.useMutation('post', '/chat');
  const uploadImage = $api.useMutation('post', '/chat/images');
  const uploadSessionImage = $api.useMutation('post', '/sessions/{session_id}/images');
  const uploadFile = $api.useMutation('post', '/sessions/{session_id}/files');
  const sessionChat = $api.useMutation('post', '/sessions/{session_id}/message');
  const stopTurn = $api.useMutation('post', '/sessions/{session_id}/stop-turn');
  const [stopError, setStopError] = useState<string | null>(null);
  const restartSession = $api.useMutation('post', '/sessions/{session_id}/restart');
  const [restartError, setRestartError] = useState<string | null>(null);
  // One idempotency key per restart the owner asked for: a retry after a lost reply or a 502 repeats
  // it, so the server continues the same restart instead of starting another.
  const restartRequest = useRef<string | null>(null);

  const serverMessages = useMemo(() => conversation.data?.messages ?? [], [conversation.data]);

  // A bubble goes away once the conversation shows the message it stood for.
  const visibleOptimistic = useMemo(() => {
    const seen = new Set(serverMessages.map((message) => message.id));
    return optimistic.filter((entry) => !(entry.acceptedId && seen.has(entry.acceptedId)));
  }, [optimistic, serverMessages]);

  // Forget a bubble once the conversation lists its message, so a changed or paged conversation
  // cannot bring it back. Adjusted while rendering, as an effect may not set state.
  if (visibleOptimistic.length !== optimistic.length) setOptimistic(visibleOptimistic);

  const refresh = useCallback(() => {
    const queryKeys = isMain
      ? [keys.mainThread(), keys.conversation()]
      : [keys.sessionNative(sessionId), keys.sessionConversation(sessionId)];
    return Promise.all(queryKeys.map((queryKey) => queryClient.invalidateQueries({ queryKey })));
  }, [isMain, queryClient, sessionId]);

  /**
   * Posts one message and returns the id the backend recorded it under. The two routes answer
   * differently: the main thread gives a delivery id, a session gives its message id. Images and
   * files are uploaded first, each its own request, so the send carries only their ids. Both
   * routes take images and files; the main thread uploads its images to `/chat/images` (the main
   * session), a session's to its own.
   */
  const post = useCallback(
    async (
      text: string,
      targetConversation: string | null,
      images?: PendingImage[],
      files?: PendingFile[]
    ): Promise<string | null | undefined> => {
      let fileIds: string[] | undefined;
      if (files && files.length > 0) {
        if (!threadSessionId) throw new Error('The thread has no session to attach files to.');
        // One at a time, so the ids stay in the order the owner attached the files.
        fileIds = [];
        for (const file of files) {
          const uploaded = await uploadFile.mutateAsync({
            params: { path: { session_id: threadSessionId } },
            body: { name: file.name, media_type: file.mediaType, data: file.data }
          });
          fileIds.push(uploaded.id);
        }
      }
      if (isMain) {
        let imageIds: string[] | undefined;
        if (images && images.length > 0) {
          const uploaded = await Promise.all(
            images.map((image) =>
              uploadImage.mutateAsync({ body: { media_type: image.mediaType, data: image.data } })
            )
          );
          imageIds = uploaded.map((response) => response.id);
        }
        const response = await mainChat.mutateAsync({
          body: {
            message: text,
            conversation_id: targetConversation,
            image_ids: imageIds,
            file_ids: fileIds
          }
        });
        // The native backend answers with the delivery id and no message body.
        return response.delivery_message_id ?? response.message?.id;
      }
      let imageIds: string[] | undefined;
      if (images && images.length > 0) {
        const uploaded = await Promise.all(
          images.map((image) =>
            uploadSessionImage.mutateAsync({
              params: { path: { session_id: sessionId } },
              body: { media_type: image.mediaType, data: image.data }
            })
          )
        );
        imageIds = uploaded.map((response) => response.id);
      }
      const response = await sessionChat.mutateAsync({
        params: { path: { session_id: sessionId } },
        body: { message: text, file_ids: fileIds, image_ids: imageIds }
      });
      return response.message_id;
    },
    [
      isMain,
      mainChat,
      sessionChat,
      sessionId,
      threadSessionId,
      uploadFile,
      uploadImage,
      uploadSessionImage
    ]
  );

  /**
   * The thread as the server holds it now, read fresh: its deliveries and, for the main thread, the
   * conversation id it reports. Throws when the thread cannot be read.
   */
  const readThread = useCallback(async (): Promise<{
    deliveries: NativeDelivery[];
    conversationId: string | null;
  }> => {
    if (isMain) {
      const { data } = await fetchClient.GET('/main-thread');
      if (!data) throw new Error('The main thread could not be read.');
      return {
        deliveries: data.native?.deliveries ?? [],
        conversationId: data.conversation_id ?? null
      };
    }
    const { data } = await fetchClient.GET('/sessions/{session_id}/native', {
      params: { path: { session_id: sessionId } }
    });
    if (!data) throw new Error('The session could not be read.');
    return { deliveries: data.deliveries, conversationId: null };
  }, [isMain, sessionId]);

  /** The messages of the thread's conversation, read fresh. Throws when they cannot be read. */
  const readMessages = useCallback(
    async (conversationId: string | null): Promise<Message[]> => {
      if (isMain) {
        if (conversationId === null) throw new Error('The main thread has no conversation.');
        const { data } = await fetchClient.GET('/conversations/{conversation_id}', {
          params: { path: { conversation_id: conversationId } }
        });
        if (!data) throw new Error('The conversation could not be read.');
        return data.messages;
      }
      const { data } = await fetchClient.GET('/sessions/{session_id}/conversation', {
        params: { path: { session_id: sessionId } }
      });
      if (!data) throw new Error('The session conversation could not be read.');
      return data.messages;
    },
    [isMain, sessionId]
  );

  /**
   * Whether a send that lost its reply was recorded. Only a new user delivery counts: reports and
   * other sources are not the owner's message. A new user delivery counts as this send only when the
   * conversation holds a user message under that delivery's id, with the sent text. Another client's
   * message therefore cannot pass for this one. False when no new user delivery landed. Null when
   * nothing can be established: a read failed, or no matching message is there.
   */
  const recordedSince = useCallback(
    async (known: ReadonlySet<string>, text: string): Promise<boolean | null> => {
      try {
        const { deliveries, conversationId } = await readThread();
        const fresh = new Set(
          deliveries
            .filter((delivery) => (delivery.source ?? 'user') === 'user')
            .map((delivery) => delivery.message_id)
            .filter((messageId) => !known.has(messageId))
        );
        if (fresh.size === 0) return false;
        const messages = await readMessages(conversationId);
        const sent = text.trim();
        const matched = messages.some(
          (message) =>
            message.role === 'user' && fresh.has(message.id) && message.content.trim() === sent
        );
        // A new user delivery with no matching message is not proof either way: unknown.
        return matched ? true : null;
      } catch {
        return null;
      }
    },
    [readMessages, readThread]
  );

  /** Posts one message and shows it at once; the caller holds the send guard. */
  const submit = useCallback(
    async (
      text: string,
      targetConversation: string | null,
      composer: boolean,
      images?: PendingImage[],
      files?: PendingFile[]
    ): Promise<boolean> => {
      let accepted = false;
      const entry: Optimistic = {
        message: {
          id: `pending-${++sequence.current}`,
          conversation_id: targetConversation ?? '',
          role: 'user',
          content: text,
          created_at: new Date().toISOString(),
          // Shown at once from what the composer already has in memory, before the upload and the
          // send both round-trip; the real message replaces this bubble once the conversation lists it.
          images: images?.map((image, index) => ({
            id: `pending-image-${index}`,
            media_type: image.mediaType,
            data: image.data
          })),
          files: files?.map((file, index) => ({
            id: `pending-file-${index}`,
            name: file.name,
            media_type: file.mediaType,
            size_bytes: file.sizeBytes,
            direction: 'to_agent' as const
          }))
        }
      };
      setSendError(null);
      setOptimistic((list) => [...list, entry]);
      // The deliveries just before this send, read now rather than taken from the last render: a
      // delivery recorded since that render is not this send's. Without this baseline a lost reply
      // cannot be checked, so the send does not go.
      let known: ReadonlySet<string>;
      try {
        known = new Set((await readThread()).deliveries.map((delivery) => delivery.message_id));
      } catch {
        setOptimistic((list) => list.filter((item) => item !== entry));
        setSendError(
          `Could not check the conversation before sending.${composer ? BACK_IN_BOX : ''}`
        );
        return false;
      }
      try {
        const acceptedId = await post(text, targetConversation, images, files);
        accepted = true;
        // Only the composer's own text is a draft; a retry must not wipe what the owner is typing.
        if (composer) clearDraft(draftKey);
        setOptimistic((list) =>
          acceptedId
            ? list.map((item) => (item === entry ? { ...item, acceptedId } : item))
            : list.filter((item) => item !== entry)
        );
        await refresh().catch(() => undefined);
      } catch (error) {
        if (!accepted) {
          setOptimistic((list) => list.filter((item) => item !== entry));
          // No reply does not mean no record. Re-read before the text goes back to the box, so it
          // is not sent a second time.
          const lost = isLostReply(error);
          let recorded = lost ? await recordedSince(known, text) : false;
          if (lost && recorded === false) {
            // The delivery may still be committing after the connection drops. Give it one more
            // bounded read while the send guard holds; recovery never sends another POST.
            await new Promise<void>((resolve) => setTimeout(resolve, 250));
            recorded = await recordedSince(known, text);
          }
          if (recorded) {
            accepted = true;
            if (composer) clearDraft(draftKey);
            setSendError(LOST_REPLY_RECORDED);
            await refresh().catch(() => undefined);
          } else {
            const unconfirmed = lost && recorded === null ? LOST_REPLY_UNCONFIRMED : '';
            setSendError(sendErrorText(error, composer) + unconfirmed);
          }
        }
      }
      return accepted;
    },
    [draftKey, post, readThread, recordedSince, refresh]
  );

  /**
   * Sends the composer's text. A message the backend refused is taken back: the bubble goes away
   * and the text returns to the box. Once accepted, a later failure to refresh does not undo it.
   * Resolves true when the backend recorded the message.
   */
  const send = useCallback(
    async (
      text: string,
      targetConversation: string | null,
      images?: PendingImage[],
      files?: PendingFile[]
    ): Promise<boolean> => {
      let accepted = false;
      await guard(async () => {
        accepted = await submit(text, targetConversation, true, images, files);
      });
      return accepted;
    },
    [guard, submit]
  );

  const retry = useCallback(
    (message: Message) =>
      guard(async () => {
        try {
          await retryMessage(
            message,
            async () => {
              if (isMain) {
                const { data } = await fetchClient.GET('/main-thread');
                return {
                  conversationId: data?.conversation_id ?? null,
                  deliveries: data?.native?.deliveries ?? [],
                  blocked: data?.native?.turn_in_flight ?? false
                };
              }
              const { data } = await fetchClient.GET('/sessions/{session_id}/native', {
                params: { path: { session_id: sessionId } }
              });
              // A session has one conversation, so the message's own id is the expected one.
              return {
                conversationId: message.conversation_id,
                deliveries: data?.deliveries ?? [],
                blocked: data?.turn_in_flight ?? false
              };
            },
            async (text, targetConversation) => {
              await submit(text, targetConversation, false);
            }
          );
          // A retry the fresh read refused leaves the screen stale; catch it up.
          await refresh().catch(() => undefined);
        } catch {
          setSendError('Could not check the delivery status. Try again.');
        }
      }),
    [guard, isMain, refresh, sessionId, submit]
  );

  const stop = useCallback(() => {
    if (!threadSessionId) return;
    setStopError(null);
    stopTurn.mutate(
      { params: { path: { session_id: threadSessionId } } },
      {
        onError: (error) =>
          setStopError(
            `Could not stop the turn${errorDetail(error) ? ` (${errorDetail(error)})` : '.'} Try again.`
          ),
        onSettled: () => void refresh().catch(() => undefined)
      }
    );
  }, [threadSessionId, refresh, stopTurn]);

  const restart = useCallback(() => {
    if (!threadSessionId) return;
    setRestartError(null);
    restartRequest.current ??= uuidV4();
    restartSession.mutate(
      {
        params: { path: { session_id: threadSessionId } },
        body: { request_id: restartRequest.current }
      },
      {
        onSuccess: () => {
          restartRequest.current = null;
          setStopError(null);
        },
        onError: (error) =>
          setRestartError(
            `Could not restart the session${errorDetail(error) ? `: ${errorDetail(error)}` : '.'} Try again.`
          ),
        onSettled: () => void refresh().catch(() => undefined)
      }
    );
  }, [threadSessionId, refresh, restartSession]);

  // The last poll of the conversation can predate the agent's reply; read it once more when the
  // turn ends.
  const busy = native?.turn_in_flight === true;
  const wasBusy = useRef(false);
  useEffect(() => {
    if (wasBusy.current && !busy) {
      void queryClient.invalidateQueries({
        queryKey: isMain ? keys.conversation() : keys.sessionConversation(sessionId)
      });
    }
    wasBusy.current = busy;
  }, [busy, isMain, queryClient, sessionId]);

  const notices = useMemo(() => deliveryNotices(native?.deliveries ?? []), [native?.deliveries]);

  return {
    /** The main thread's header data. Undefined for a session's conversation. */
    info,
    /** The thread's native state: the turn, the deliveries and the agent kind. */
    native,
    /** The session the thread belongs to, for stop and the requests list. */
    sessionId: threadSessionId,
    /** Where the unsent text is kept. */
    draftKey,
    /** Where the messages were written, shown in the prompt: `main`, or the session's title. */
    context,
    /** The thread itself is read, so the draft key is known. */
    threadKnown: thread.data !== undefined,
    /** The thread is read, and its conversation too when the thread has one. */
    loaded: thread.data !== undefined && (!conversationEnabled || conversation.data !== undefined),
    loadFailed: thread.isError && thread.data === undefined,
    reload: () => void thread.refetch(),
    conversationId,
    messages: [...serverMessages, ...visibleOptimistic.map((entry) => entry.message)],
    conversationFailed: conversation.isError,
    reloadConversation: () => void conversation.refetch(),
    busy,
    sendPending,
    sendError,
    notices,
    send,
    retry,
    stop,
    stopping: stopTurn.isPending,
    stopError,
    /** The server can restart this thread's native session (main thread or standalone session). */
    restartable: native?.restartable === true,
    /** Deletes the native session and fails the open turn; see POST /sessions/{id}/restart. */
    restart,
    restarting: restartSession.isPending,
    restartError
  };
}

export type ThreadView = ReturnType<typeof useThread>;
