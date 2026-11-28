import { defineConfig, devices } from "@playwright/test";

// Chromium against a real Rezify (REZIFY_IT_*; scripts/server-it.sh sets them) and the
// static test page. The browser's own push service is replaced by a stub subscription;
// pushes reach the service worker through DevTools' ServiceWorker.deliverPushMessage.
export default defineConfig({
  testDir: "e2e",
  timeout: 30_000,
  retries: 0,
  use: { baseURL: "http://127.0.0.1:4321", ...devices["Desktop Chrome"] },
  projects: [{ name: "chromium", use: { browserName: "chromium", channel: "chromium" } }],
  // channel "chromium": the full browser in new headless mode; headless shell denies notifications.
  webServer: { command: "node e2e/serve.mjs", url: "http://127.0.0.1:4321/", reuseExistingServer: false },
});
