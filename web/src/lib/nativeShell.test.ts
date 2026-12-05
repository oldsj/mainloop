import { afterEach, describe, expect, it, vi } from 'vitest';
import {
  inNativeShell,
  openNativeDeviceSettings,
  sessionExpiredInNativeShell
} from './nativeShell';

type Handler = { postMessage: ReturnType<typeof vi.fn> };

function installShell(reply: (message: unknown) => Promise<unknown>): Handler {
  const handler = { postMessage: vi.fn(reply) };
  (window as unknown as { webkit: unknown }).webkit = { messageHandlers: { mainloop: handler } };
  return handler;
}

afterEach(() => {
  delete (window as unknown as { webkit?: unknown }).webkit;
});

describe('the iPhone app shell', () => {
  it('is absent in a browser', () => {
    expect(inNativeShell()).toBe(false);
  });

  it('asks the app for a new session and for its own settings', () => {
    const shell = installShell(async () => undefined);
    expect(inNativeShell()).toBe(true);
    sessionExpiredInNativeShell();
    openNativeDeviceSettings();
    expect(shell.postMessage.mock.calls).toEqual([
      [{ type: 'sessionExpired' }],
      [{ type: 'openDeviceSettings' }]
    ]);
  });
});
