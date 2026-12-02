import type { NextConfig } from "next";
import { IMAGE_FILES, SERVER_EXTERNAL } from "next-app-kit/image";

const config: NextConfig = {
  output: "standalone",
  // The runtime (backend/app.ts) lives on globalThis and is opened from several bundles (the stations' routes, /mcp, /api/v1, the pages),
  // so the kit and Sesamcp are one plain Node copy for all of them (kit README, "Wiring an app"). pino stays a plain require too.
  // next-app-kit-ui is never listed: its components must be bundled.
  serverExternalPackages: [...SERVER_EXTERNAL, "pino"],
  // The operator's token command and the entrypoint, which no route imports.
  outputFileTracingIncludes: { "*": IMAGE_FILES },
  // Pages live under app/[lang]; an address no route matches gets app/global-not-found.tsx.
  experimental: { globalNotFound: true },
  images: { unoptimized: true },
  // This directory is the app's root, although the repository around it holds the station too.
  turbopack: { root: import.meta.dirname },
};

export default config;
