/**
 * The iPhone app's shell (docs/specs/ios-app.md): the app shows this web app in a web view and keeps
 * native only what has to be. It exposes one message handler, `mainloop`, that answers each message
 * (WebKit's `postMessage` returns a promise). The page asks; it never holds a key or the web
 * session's token (an HttpOnly cookie).
 *
 * - `sessionExpired`: the app starts a new web session and reloads the page.
 * - `openDeviceSettings`: the app's own This iPhone screen.
 */

interface MessageHandler {
  postMessage(message: unknown): Promise<unknown> | undefined;
}

interface WebKitWindow {
  webkit?: { messageHandlers?: { mainloop?: MessageHandler } };
}

function handler(): MessageHandler | null {
  if (typeof window === 'undefined') return null;
  const h = (window as WebKitWindow).webkit?.messageHandlers?.mainloop;
  return h && typeof h.postMessage === 'function' ? h : null;
}

/** True when the page runs inside the iPhone app. */
export function inNativeShell(): boolean {
  return handler() !== null;
}

/** Tells the app the web session lapsed (a 401): it starts a new one and reloads the page. */
export function sessionExpiredInNativeShell(): void {
  void handler()
    ?.postMessage({ type: 'sessionExpired' })
    ?.catch(() => undefined);
}

/** Opens the app's own This iPhone screen (the device, notifications, Sign out). */
export function openNativeDeviceSettings(): void {
  void handler()
    ?.postMessage({ type: 'openDeviceSettings' })
    ?.catch(() => undefined);
}
