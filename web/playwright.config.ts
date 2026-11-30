import { defineConfig, devices } from '@playwright/test';

/**
 * The browser tests for the main-thread chat (`e2e/`). By default the app is served by Vite with
 * Mock Service Worker and the e2e seed (`src/test/msw/e2e-seed.ts`): a fake runner behind the live
 * view and fixtures for the requests, so the run is deterministic and needs no backend or secrets.
 * CI runs exactly this. Both shells are covered: a desktop window and a Pixel 5 (393x851).
 *
 * `E2E_BASE_URL` runs the same specs against a deployed instance instead, such as mainloop-dev;
 * no server is started then. See web/README.md, "Browser tests".
 */
const target = process.env.E2E_BASE_URL;
const port = Number(process.env.E2E_PORT ?? 5183);

export default defineConfig({
  testDir: './e2e',
  // The dev server compiles on first load, and a scripted turn runs for about ten seconds, a real agent's much longer.
  timeout: target ? 300_000 : 60_000,
  expect: { timeout: 15_000 },
  fullyParallel: true,
  forbidOnly: !!process.env.CI,
  retries: process.env.CI ? 1 : 0,
  reporter: process.env.CI ? 'github' : 'list',
  use: {
    baseURL: target ?? `http://127.0.0.1:${port}`,
    trace: 'on-first-retry',
    // The live view's own channel is a websocket, which a service worker may intercept.
    serviceWorkers: 'allow'
  },
  webServer: target
    ? undefined
    : {
        command: `VITE_MSW=1 VITE_MSW_SEED=e2e node_modules/.bin/vite --host 127.0.0.1 --port ${port} --strictPort`,
        url: `http://127.0.0.1:${port}`,
        // Never reuse a server someone else started: it may not serve the e2e seed.
        reuseExistingServer: false,
        timeout: 120_000
      },
  projects: [
    { name: 'desktop', use: { ...devices['Desktop Chrome'] } },
    { name: 'mobile', use: { ...devices['Pixel 5'] } }
  ]
});
