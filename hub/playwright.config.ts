// End-to-end tests against `next dev` (conventions: Next.js app), signed in through the kit's test-only route, which exists only with
// STATION_E2E=1 outside a production build. The server's data lives in a new temporary directory each run.
import { mkdtempSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { defineConfig } from "@playwright/test";

const PORT = 3100;
// Made once, in the main process; the workers that load this file again inherit it.
process.env.E2E_DATA_DIR ??= mkdtempSync(join(tmpdir(), "station-e2e-"));

export default defineConfig({
  testDir: "e2e",
  globalTeardown: "./e2e/teardown.ts",
  forbidOnly: !!process.env.CI,
  retries: process.env.CI ? 1 : 0,
  reporter: process.env.CI ? [["github"], ["html", { open: "never" }]] : "list",
  // The dev server compiles each route on its first request, which on CI's runners can take longer than the default 5 seconds.
  expect: { timeout: process.env.CI ? 15_000 : 5_000 },
  use: { baseURL: `http://localhost:${PORT}`, trace: "retain-on-failure" },
  webServer: {
    command: `next dev -p ${PORT}`,
    url: `http://localhost:${PORT}/health`,
    reuseExistingServer: false,
    timeout: 120_000,
    env: {
      DATA_DIR: process.env.E2E_DATA_DIR,
      PUBLIC_URL: `http://localhost:${PORT}`,
      PORT: String(PORT),
      STATION_E2E: "1",
      STATION_SECRET: "e2e-secret-".padEnd(48, "x"),
      STATION_ALLOWED_EMAILS: "ada@example.com",
      // Sign-in by email is on, so the instance has a way in; the tests never send a mail.
      STATION_SMTP_URL: "smtp://127.0.0.1:2525",
    },
  },
});
