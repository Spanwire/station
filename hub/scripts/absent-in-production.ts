// The test sign-in route is absent from a production build (`npm run build` first): the standalone server, started with STATION_E2E=1,
// has no handler for it (Next.js answers a route without one 405) and sets no cookie. The kit is a plain require here (next.config.ts), so
// testSignInRoute runs when the server loads the route and returns no handler under NODE_ENV=production; this checks that answer.
import { spawn } from "node:child_process";
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

const PORT = 3100;
const fail = (message: string) => {
  console.error(`absent-in-production: ${message}`);
  process.exitCode = 1;
};

const data = mkdtempSync(join(tmpdir(), "station-absent-"));
const server = spawn("node", [".next/standalone/server.js"], {
  env: {
    ...process.env,
    NODE_ENV: "production",
    DATA_DIR: data,
    PUBLIC_URL: `http://localhost:${PORT}`,
    PORT: String(PORT),
    STATION_E2E: "1",
    STATION_SECRET: "absent-secret-".padEnd(48, "x"),
    STATION_ALLOWED_EMAILS: "ada@example.com",
    STATION_SMTP_URL: "smtp://127.0.0.1:2525",
    STATION_SMTP_FROM: "hub@example.com",
  },
  stdio: "inherit",
  detached: true,
});
try {
  let up = false;
  for (let i = 0; i < 60 && !up; i++) {
    up = await fetch(`http://localhost:${PORT}/health`).then(
      (r) => r.ok,
      () => false,
    );
    if (!up) await new Promise((r) => setTimeout(r, 500));
  }
  if (!up) fail("the server did not answer /health");
  else {
    const r = await fetch(`http://localhost:${PORT}/api/test/sign-in?email=ada@example.com`, { redirect: "manual" });
    if (r.status !== 404 && r.status !== 405) fail(`GET /api/test/sign-in answered ${r.status}`);
    if (r.headers.get("set-cookie")) fail("GET /api/test/sign-in set a cookie");
    if (!process.exitCode) console.log(`absent-in-production: GET /api/test/sign-in answers ${r.status} without a cookie`);
  }
} finally {
  process.kill(-server.pid!, "SIGTERM");
  rmSync(data, { recursive: true, force: true });
}
