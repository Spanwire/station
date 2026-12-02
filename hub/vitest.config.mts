import { fileURLToPath } from "node:url";
import { defineConfig } from "vitest/config";

export default defineConfig({
  // Every test file keeps its data in a temporary directory (tests/setup.ts); the suite prints no log lines.
  test: {
    environment: "node",
    include: ["tests/**/*.test.ts"],
    env: { STATION_LOG_LEVEL: "silent" },
    setupFiles: ["tests/setup.ts"],
  },
  resolve: { alias: { "@": fileURLToPath(new URL(".", import.meta.url)) } },
});
