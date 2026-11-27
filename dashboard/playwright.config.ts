import { defineConfig, devices } from "@playwright/test";

// End-to-end tests against a real server (e2e/stack.sh: PostgreSQL, every role, fake
// webhook receiver). Run `npm run build` first so the binary embeds the current UI.
export default defineConfig({
  testDir: "e2e",
  // One server and one set of members: tests run in order.
  workers: 1,
  fullyParallel: false,
  forbidOnly: !!process.env.CI,
  retries: 0,
  timeout: 30_000,
  reporter: process.env.CI ? "github" : "list",
  globalSetup: "./e2e/global-setup.ts",
  use: {
    baseURL: "http://127.0.0.1:8090",
    trace: "retain-on-failure",
  },
  projects: [{ name: "chromium", use: { ...devices["Desktop Chrome"] } }],
  webServer: {
    command: "bash e2e/stack.sh",
    url: "http://127.0.0.1:8090/healthz",
    timeout: 180_000,
    reuseExistingServer: false,
    stdout: "ignore",
    stderr: "pipe",
  },
});
