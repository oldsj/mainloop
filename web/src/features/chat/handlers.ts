import { http, HttpResponse } from 'msw';
import { API_URL } from '@/api/config';
import type { components } from '@/api/schema.gen';
import {
  CONVERSATION_ID,
  deliveryFixture,
  MAIN_SESSION_ID,
  mainThreadFixture,
  messageFixture,
  nativeFixture,
  providerFixture,
  sessionFixture
} from './fixtures';
import type {
  ChatMessage,
  MainProviderInfo,
  MainThreadInfo,
  NativeSessionInfo,
  ProviderProfile
} from './types';

type Schemas = components['schemas'];

/** The built-in Claude and Codex profiles' /model and /effort choices, as the real registry lists
 * them (see server/internal/providers), for a backend a test does not otherwise configure. */
export const CLAUDE_PROFILE: ProviderProfile = {
  id: 'claude',
  display_name: 'Claude Code',
  runtime_adapter: 'kagent',
  native_provider: 'claude',
  configuration_revision: 'native-v1',
  agents: {},
  aliases: [],
  enabled: true,
  capabilities: [],
  models: [
    { id: 'claude-sonnet-5', label: 'Sonnet 5' },
    { id: 'claude-opus-5', label: 'Opus 5' },
    { id: 'claude-haiku-4-5-20251001', label: 'Haiku 4.5' },
    { id: 'claude-fable-5-1', label: 'Fable 5.1' }
  ],
  default_model: 'claude-sonnet-5',
  effort_levels: ['low', 'medium', 'high', 'xhigh', 'max'],
  default_effort: 'medium'
};
export const CODEX_PROFILE: ProviderProfile = {
  ...CLAUDE_PROFILE,
  id: 'codex',
  display_name: 'Codex',
  native_provider: 'codex',
  models: [{ id: 'gpt-6.1-sol', label: 'GPT-6.1 Sol' }],
  default_model: 'gpt-6.1-sol',
  effort_levels: ['low', 'medium', 'high']
};

/** A refusal the next request gets: the status, the detail, and the contract's `code` when it has one. */
export interface Refusal {
  status: number;
  detail: string;
  code?: Schemas['CodedHTTPError']['code'];
}

/** The body a refusal answers with: `code` is present only when the refusal has one. */
const refusalBody = ({ detail, code }: Refusal) => (code ? { detail, code } : { detail });

/** One session's conversation, as its native routes read it. */
export interface SessionThreadState {
  native: NativeSessionInfo;
  messages: ChatMessage[];
}

/**
 * A send whose reply never reaches the client, so the client sees a network error. `recorded` lands
 * the message first, as the backend does before it answers. `unrecorded` fails before anything is
 * stored.
 */
export type LostSend = 'recorded' | 'unrecorded';

/** The routes a test can hold open: the request is recorded, then waits until released. */
export type HeldRoute = 'chat' | 'stop-turn' | 'conversation';

export interface ChatBackendState {
  mainThread: MainThreadInfo;
  messages: ChatMessage[];
  /** Pending request ids that `GET /sessions/{id}/hitl` returns for the main session. */
  hitlIds: string[];
  /** Every `POST /chat` body the backend received, in order. */
  chatPosts: Schemas['ChatRequest'][];
  /** Every `POST /chat/images` body the backend received, in order. */
  imageUploads: Schemas['ChatImageUpload'][];
  /** Every `POST /sessions/{id}/images` the backend received, with the session it went to, in order. */
  sessionImageUploads: { sessionId: string; body: Schemas['ChatImageUpload'] }[];
  /** Uploaded images, by id, available to a send that names them in `image_ids`. */
  uploadedImages: Record<string, Schemas['ChatMessageImage']>;
  /** Every `POST /sessions/{id}/files` the backend received, with the session it went to, in order. */
  fileUploads: { sessionId: string; body: Schemas['SessionFileUpload'] }[];
  /**
   * Files by id, served by `GET /sessions/{id}/files/{file_id}`: every upload, and any a test puts
   * here as a file an agent shared.
   */
  files: Record<string, Schemas['SessionFileContent']>;
  /** Every `POST /sessions/{id}/message` body the backend received, by session, in order. */
  sessionPosts: Record<string, Schemas['SessionMessageRequest'][]>;
  /** Every session id that got a stop-turn POST. */
  stopped: string[];
  /** Stop-turn answers 502, as a runtime that never confirms a cancel does. */
  failStop: boolean;
  /** Every `POST /sessions/{id}/restart` the backend received, in order. */
  restarts: { sessionId: string; body: Schemas['SessionRestartRequest'] }[];
  /** How many times `GET /main-thread` was read. */
  mainThreadReads: number;
  /** How many times `GET /main-thread/provider` was read, failed reads included. */
  providerReads: number;
  /** The next `POST /chat` is refused this way, then the field clears. */
  rejectNextChat: Refusal | null;
  /** The next send, to either route, loses its reply. The flag clears after one send. */
  lostSend: LostSend | null;
  /** Sessions other than the main one, created on first use: their native state and messages. */
  sessionThreads: Record<string, SessionThreadState>;
  /** Every `PUT /main-thread/provider` body the backend received, in order. */
  providerPosts: Schemas['MainProviderSelection'][];
  /** The next provider PUT is refused this way, then the field clears. */
  rejectNextProvider: Refusal | null;
  /** The next provider PUT loses its reply, as `lostSend` does for a send. The flag clears after one. */
  lostProvider: LostSend | null;
  /** How many provider reads fail before they succeed again. Each failed read counts once. */
  failProviderReads: number;
  /** The profiles `GET /providers` serves: /model and /effort's source of models and levels. */
  providers: ProviderProfile[];
  /** Every `POST /sessions/{id}/model` body the backend received, by session, in order. */
  modelPosts: { sessionId: string; body: Schemas['SessionModelRequest'] }[];
  /** Every `POST /sessions/{id}/effort` body the backend received, by session, in order. */
  effortPosts: { sessionId: string; body: Schemas['SessionEffortRequest'] }[];
  /** Every `POST /sessions/{id}/web-fetch` body the backend received, by session, in order. */
  webFetchPosts: { sessionId: string; body: Schemas['SessionWebFetchRequest'] }[];
}

/** The provider a completed selection leaves behind: chosen, prepared and confirmed. */
function providerAfterSelection(
  current: MainThreadInfo['provider'],
  selection: Schemas['MainProviderSelection']
): MainProviderInfo {
  return {
    ...(current ?? providerFixture()),
    desired_provider: selection.provider,
    effective_provider: selection.provider,
    status: 'ready',
    error: null,
    recoverable: false
  };
}

const url = (path: string) => `${API_URL}${path}`;

/** The conversation id a session's messages carry. A session has one conversation. */
const sessionConversationId = (sessionId: string) => `conv-${sessionId}`;

/** Marks the in-flight deliveries completed and the turn over. */
function completeTurn(native: NativeSessionInfo): NativeSessionInfo {
  return {
    ...native,
    turn_in_flight: false,
    deliveries: native.deliveries.map((delivery) =>
      delivery.state === 'recorded' ? { ...delivery, state: 'completed' } : delivery
    )
  };
}

/** Records a delivery for the message and starts the turn, as the native backend does. */
function startTurn(native: NativeSessionInfo, messageId: string): NativeSessionInfo {
  return {
    ...native,
    turn_in_flight: true,
    deliveries: [
      ...native.deliveries,
      deliveryFixture({ message_id: messageId, state: 'recorded' })
    ]
  };
}

/**
 * An in-memory main thread and session conversations behind the contract's chat routes. Tests read
 * and edit `state` to set up a scenario (a failed delivery, a turn in flight) and to assert what
 * was sent; the local stack (`VITE_MSW=1`) can spread `handlers` for a working demo.
 */
export function createChatBackend(
  initial: Partial<ChatBackendState> = {},
  options: {
    autoEndTurnMs?: number;
    /** What every auto-ended turn replies; `Echo: <message>` when not given. */
    reply?: string;
  } = {}
) {
  const freshState = (): ChatBackendState => ({
    mainThread: mainThreadFixture(),
    messages: [],
    hitlIds: [],
    chatPosts: [],
    imageUploads: [],
    sessionImageUploads: [],
    uploadedImages: {},
    fileUploads: [],
    files: {},
    sessionPosts: {},
    stopped: [],
    failStop: false,
    restarts: [],
    mainThreadReads: 0,
    providerReads: 0,
    rejectNextChat: null,
    lostSend: null,
    sessionThreads: {},
    providerPosts: [],
    rejectNextProvider: null,
    lostProvider: null,
    failProviderReads: 0,
    providers: [CLAUDE_PROFILE, CODEX_PROFILE],
    modelPosts: [],
    effortPosts: [],
    webFetchPosts: [],
    ...initial
  });
  const state = freshState();
  let counter = state.messages.length;
  const pendingTurns = new Set<ReturnType<typeof setTimeout>>();
  const holds = new Map<HeldRoute, { gate: Promise<void>; release: () => void }>();

  /**
   * Holds the next request on `route` after the handler records it, so a test can look at the page
   * while that request is in flight. Returns the release, which lets the held request finish.
   */
  function hold(route: HeldRoute): () => void {
    let release = () => {};
    const gate = new Promise<void>((resolve) => {
      release = resolve;
    });
    const held = { gate, release };
    holds.set(route, held);
    return () => {
      if (holds.get(route) === held) holds.delete(route);
      release();
    };
  }

  /** Waits at a held route; a route that is not held passes straight through. */
  async function waitHeld(route: HeldRoute) {
    await holds.get(route)?.gate;
  }

  /**
   * Puts the backend back to its starting state and drops any scheduled turn end. Tests that share
   * the default backend call this between cases, so one case's messages cannot leak into the next.
   */
  function reset() {
    for (const timer of pendingTurns) clearTimeout(timer);
    pendingTurns.clear();
    for (const held of holds.values()) held.release();
    holds.clear();
    Object.assign(state, freshState());
    counter = state.messages.length;
  }

  /** Takes the lost-send flag, so only the send that is starting now loses its reply. */
  function takeLostSend(): LostSend | null {
    const lost = state.lostSend;
    state.lostSend = null;
    return lost;
  }

  /** Takes the lost-provider flag, so only the write that is starting now loses its reply. */
  function takeLostProvider(): LostSend | null {
    const lost = state.lostProvider;
    state.lostProvider = null;
    return lost;
  }

  /** Runs a turn's end later, when the backend was asked to auto-end turns. */
  function scheduleTurnEnd(end: () => void) {
    if (options.autoEndTurnMs === undefined) return;
    const timer = setTimeout(() => {
      pendingTurns.delete(timer);
      end();
    }, options.autoEndTurnMs);
    pendingTurns.add(timer);
  }

  /** A session's state, created on first use. Its messages are replaced, never edited in place. */
  function sessionThread(sessionId: string): SessionThreadState {
    return (
      state.sessionThreads[sessionId] ?? {
        native: nativeFixture({ session_id: sessionId }),
        messages: []
      }
    );
  }

  function putSessionThread(sessionId: string, thread: SessionThreadState) {
    state.sessionThreads = { ...state.sessionThreads, [sessionId]: thread };
  }

  /**
   * Ends the running turn the way the native backend does: the user message's delivery completes,
   * and the agent's reply, when given, joins the conversation.
   */
  function endTurn(reply?: string) {
    state.mainThread = {
      ...state.mainThread,
      native: completeTurn(state.mainThread.native ?? nativeFixture())
    };
    if (reply)
      state.messages = [
        ...state.messages,
        messageFixture({
          id: `reply-${++counter}`,
          conversation_id: state.mainThread.conversation_id ?? CONVERSATION_ID,
          role: 'assistant',
          content: reply,
          created_at: new Date().toISOString()
        })
      ];
  }

  /** The session's counterpart of `endTurn`. */
  function endSessionTurn(sessionId: string, reply?: string) {
    const thread = sessionThread(sessionId);
    const messages = reply
      ? [
          ...thread.messages,
          messageFixture({
            id: `reply-${++counter}`,
            conversation_id: sessionConversationId(sessionId),
            role: 'assistant',
            content: reply,
            created_at: new Date().toISOString()
          })
        ]
      : thread.messages;
    putSessionThread(sessionId, { native: completeTurn(thread.native), messages });
  }

  /** The message-side view of uploaded files a send named: no bytes. */
  function attachedFiles(ids: string[] | undefined): Schemas['MessageFile'][] | undefined {
    const files = (ids ?? []).flatMap((id) => {
      const file = state.files[id];
      return file
        ? [
            {
              id,
              name: file.name,
              media_type: file.media_type,
              size_bytes: file.size_bytes,
              direction: 'to_agent' as const
            }
          ]
        : [];
    });
    return files.length > 0 ? files : undefined;
  }

  /** The native state behind session_id, main or worker, or undefined for an unknown one. */
  function nativeFor(sessionId: string): NativeSessionInfo | undefined {
    if (sessionId === MAIN_SESSION_ID) return state.mainThread.native ?? undefined;
    return state.sessionThreads[sessionId]?.native;
  }

  function putNativeFor(sessionId: string, native: NativeSessionInfo) {
    if (sessionId === MAIN_SESSION_ID) {
      state.mainThread = { ...state.mainThread, native };
      return;
    }
    putSessionThread(sessionId, { ...sessionThread(sessionId), native });
  }

  const handlers = [
    http.get(url('/providers'), () => HttpResponse.json(state.providers)),
    http.post(url('/sessions/:sessionId/model'), async ({ params, request }) => {
      const sessionId = params.sessionId as string;
      const body = (await request.json()) as Schemas['SessionModelRequest'];
      state.modelPosts = [...state.modelPosts, { sessionId, body }];
      const native = nativeFor(sessionId);
      if (!native) return HttpResponse.json({ detail: 'Session not found' }, { status: 404 });
      putNativeFor(sessionId, { ...native, model_override: body.model });
      const response: Schemas['SessionModelEffort'] = {
        session_id: sessionId,
        model: body.model,
        effort: native.effort_override ?? null
      };
      return HttpResponse.json(response);
    }),
    http.post(url('/sessions/:sessionId/effort'), async ({ params, request }) => {
      const sessionId = params.sessionId as string;
      const body = (await request.json()) as Schemas['SessionEffortRequest'];
      state.effortPosts = [...state.effortPosts, { sessionId, body }];
      const native = nativeFor(sessionId);
      if (!native) return HttpResponse.json({ detail: 'Session not found' }, { status: 404 });
      putNativeFor(sessionId, { ...native, effort_override: body.effort });
      const response: Schemas['SessionModelEffort'] = {
        session_id: sessionId,
        model: native.model_override ?? null,
        effort: body.effort
      };
      return HttpResponse.json(response);
    }),
    http.post(url('/sessions/:sessionId/web-fetch'), async ({ params, request }) => {
      const sessionId = params.sessionId as string;
      const body = (await request.json()) as Schemas['SessionWebFetchRequest'];
      state.webFetchPosts = [...state.webFetchPosts, { sessionId, body }];
      const native = nativeFor(sessionId) ?? sessionThread(sessionId).native;
      const webFetch = { ...native.web_fetch, session_id: sessionId, enabled: body.enabled };
      putNativeFor(sessionId, { ...native, web_fetch: webFetch });
      return HttpResponse.json(webFetch);
    }),
    http.get(url('/main-thread'), () => {
      state.mainThreadReads += 1;
      return HttpResponse.json(state.mainThread);
    }),
    http.get(url('/main-thread/provider'), () => {
      state.providerReads += 1;
      if (state.failProviderReads > 0) {
        state.failProviderReads -= 1;
        return HttpResponse.error();
      }
      return HttpResponse.json(state.mainThread.provider ?? providerFixture());
    }),
    http.put(url('/main-thread/provider'), async ({ request }) => {
      const body = (await request.json()) as Schemas['MainProviderSelection'];
      state.providerPosts = [...state.providerPosts, body];
      if (state.rejectNextProvider) {
        const refusal = state.rejectNextProvider;
        state.rejectNextProvider = null;
        return HttpResponse.json(refusalBody(refusal), { status: refusal.status });
      }
      const lost = takeLostProvider();
      if (lost === 'unrecorded') return HttpResponse.error();
      const next = providerAfterSelection(state.mainThread.provider, body);
      state.mainThread = { ...state.mainThread, provider: next };
      if (lost === 'recorded') return HttpResponse.error();
      return HttpResponse.json(next);
    }),
    http.get(url('/conversations/:conversationId'), async ({ params }) => {
      await waitHeld('conversation');
      if (params.conversationId !== state.mainThread.conversation_id)
        return HttpResponse.json({ detail: 'Conversation not found' }, { status: 404 });
      const now = state.messages.at(-1)?.created_at ?? '2026-01-01T10:00:00Z';
      const body: Schemas['ConversationResponse'] = {
        conversation: {
          id: params.conversationId as string,
          user_id: 'dev-user',
          title: null,
          summary: null,
          summarized_through_id: null,
          message_count: state.messages.length,
          created_at: now,
          updated_at: now
        },
        messages: state.messages
      };
      return HttpResponse.json(body);
    }),
    http.post(url('/chat/images'), async ({ request }) => {
      const body = (await request.json()) as Schemas['ChatImageUpload'];
      state.imageUploads.push(body);
      const id = `img-${++counter}`;
      state.uploadedImages = {
        ...state.uploadedImages,
        [id]: { id, media_type: body.media_type, data: body.data }
      };
      const response: Schemas['ChatImageUploadResponse'] = {
        id,
        media_type: body.media_type,
        size_bytes: Math.ceil((body.data.length * 3) / 4)
      };
      return HttpResponse.json(response);
    }),
    http.post(url('/sessions/:sessionId/images'), async ({ params, request }) => {
      const body = (await request.json()) as Schemas['ChatImageUpload'];
      state.sessionImageUploads.push({ sessionId: params.sessionId as string, body });
      const id = `img-${++counter}`;
      state.uploadedImages = {
        ...state.uploadedImages,
        [id]: { id, media_type: body.media_type, data: body.data }
      };
      const response: Schemas['ChatImageUploadResponse'] = {
        id,
        media_type: body.media_type,
        size_bytes: Math.ceil((body.data.length * 3) / 4)
      };
      return HttpResponse.json(response);
    }),
    http.post(url('/sessions/:sessionId/files'), async ({ params, request }) => {
      const body = (await request.json()) as Schemas['SessionFileUpload'];
      state.fileUploads.push({ sessionId: params.sessionId as string, body });
      const id = `file-${++counter}`;
      const sizeBytes = Math.ceil((body.data.length * 3) / 4);
      state.files = {
        ...state.files,
        [id]: {
          id,
          name: body.name,
          media_type: body.media_type,
          size_bytes: sizeBytes,
          data: body.data
        }
      };
      const response: Schemas['SessionFileRef'] = {
        id,
        name: body.name,
        media_type: body.media_type,
        size_bytes: sizeBytes
      };
      return HttpResponse.json(response);
    }),
    http.get(url('/sessions/:sessionId/files/:fileId'), ({ params }) => {
      const file = state.files[params.fileId as string];
      if (!file) return HttpResponse.json({ detail: 'File not found' }, { status: 404 });
      return HttpResponse.json(file);
    }),
    http.post(url('/chat'), async ({ request }) => {
      const body = (await request.json()) as Schemas['ChatRequest'];
      state.chatPosts.push(body);
      await waitHeld('chat');
      if (state.rejectNextChat) {
        const refusal = state.rejectNextChat;
        state.rejectNextChat = null;
        return HttpResponse.json(refusalBody(refusal), { status: refusal.status });
      }
      if (state.mainThread.native?.turn_in_flight)
        return HttpResponse.json({ detail: 'A turn is already running.' }, { status: 409 });
      const lost = takeLostSend();
      if (lost === 'unrecorded') return HttpResponse.error();
      const conversationId = state.mainThread.conversation_id ?? CONVERSATION_ID;
      const images = body.image_ids
        ?.map((imageId) => state.uploadedImages[imageId])
        .filter((image): image is Schemas['ChatMessageImage'] => image !== undefined);
      const message = messageFixture({
        id: `sent-${++counter}`,
        conversation_id: conversationId,
        content: body.message,
        created_at: new Date().toISOString(),
        images: images && images.length > 0 ? images : undefined,
        files: attachedFiles(body.file_ids)
      });
      state.messages = [...state.messages, message];
      // Native answer: the message is recorded and the turn starts; the reply comes later.
      state.mainThread = {
        ...state.mainThread,
        conversation_id: conversationId,
        native: startTurn(state.mainThread.native ?? nativeFixture(), message.id)
      };
      scheduleTurnEnd(() => endTurn(options.reply ?? `Echo: ${body.message}`));
      if (lost === 'recorded') return HttpResponse.error();
      const response: Schemas['ChatResponse'] = {
        conversation_id: conversationId,
        message: null,
        spawned_session_id: null,
        pending: true,
        delivery_message_id: message.id,
        status: 'ok'
      };
      return HttpResponse.json(response);
    }),
    http.get(url('/sessions/:sessionId/native'), ({ params }) => {
      const sessionId = params.sessionId as string;
      return HttpResponse.json(nativeFor(sessionId) ?? sessionThread(sessionId).native);
    }),
    http.get(url('/sessions/:sessionId/conversation'), ({ params }) => {
      const sessionId = params.sessionId as string;
      const body: Schemas['SessionConversationResponse'] = {
        session: sessionFixture(sessionId),
        messages: sessionThread(sessionId).messages
      };
      return HttpResponse.json(body);
    }),
    http.post(url('/sessions/:sessionId/message'), async ({ params, request }) => {
      const sessionId = params.sessionId as string;
      const body = (await request.json()) as Schemas['SessionMessageRequest'];
      state.sessionPosts = {
        ...state.sessionPosts,
        [sessionId]: [...(state.sessionPosts[sessionId] ?? []), body]
      };
      const thread = sessionThread(sessionId);
      if (thread.native.turn_in_flight)
        return HttpResponse.json({ detail: 'A turn is already running.' }, { status: 409 });
      const lost = takeLostSend();
      if (lost === 'unrecorded') return HttpResponse.error();
      const images = body.image_ids
        ?.map((imageId) => state.uploadedImages[imageId])
        .filter((image): image is Schemas['ChatMessageImage'] => image !== undefined);
      const message = messageFixture({
        id: `sent-${++counter}`,
        conversation_id: sessionConversationId(sessionId),
        content: body.message,
        created_at: new Date().toISOString(),
        images: images && images.length > 0 ? images : undefined,
        files: attachedFiles(body.file_ids)
      });
      putSessionThread(sessionId, {
        native: startTurn(thread.native, message.id),
        messages: [...thread.messages, message]
      });
      scheduleTurnEnd(() => endSessionTurn(sessionId, options.reply ?? `Echo: ${body.message}`));
      if (lost === 'recorded') return HttpResponse.error();
      const response: Schemas['SessionMessageResponse'] = {
        status: 'ok',
        message_id: message.id
      };
      return HttpResponse.json(response);
    }),
    http.post(url('/sessions/:sessionId/stop-turn'), async ({ params }) => {
      state.stopped.push(params.sessionId as string);
      await waitHeld('stop-turn');
      if (state.failStop)
        return HttpResponse.json(
          { detail: 'Could not stop the turn: A2A CancelTask outcome unknown (timeout)' },
          { status: 502 }
        );
      const body: Schemas['SessionStopTurnResponse'] = { status: 'stopped' };
      return HttpResponse.json(body);
    }),
    http.post(url('/sessions/:sessionId/restart'), async ({ params, request }) => {
      const sessionId = params.sessionId as string;
      const body = (await request.json()) as Schemas['SessionRestartRequest'];
      state.restarts = [...state.restarts, { sessionId, body }];
      // The open turn fails and nothing is in flight any more.
      const fail = (native: NativeSessionInfo): NativeSessionInfo => ({
        ...native,
        turn_in_flight: false,
        deliveries: native.deliveries.map((delivery) =>
          ['recorded', 'sending', 'delivered'].includes(delivery.state)
            ? { ...delivery, state: 'failed', detail: 'the native session was restarted' }
            : delivery
        )
      });
      if (sessionId === MAIN_SESSION_ID && state.mainThread.native)
        state.mainThread = { ...state.mainThread, native: fail(state.mainThread.native) };
      const response: Schemas['SessionRestartResponse'] = {
        status: 'restarted',
        failed_message_ids: []
      };
      return HttpResponse.json(response);
    }),
    http.get(url('/sessions/:sessionId/hitl'), ({ params }) =>
      HttpResponse.json(params.sessionId === MAIN_SESSION_ID ? state.hitlIds : [])
    )
  ];

  return { state, handlers, endTurn, endSessionTurn, hold, reset };
}
