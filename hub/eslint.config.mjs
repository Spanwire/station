import { defineConfig, globalIgnores } from "eslint/config";
import nextVitals from "eslint-config-next/core-web-vitals";
import nextTs from "eslint-config-next/typescript";
import prettier from "eslint-config-prettier/flat";

// The frontend/backend boundary: the frontend imports the backend only through backend/index.ts (conventions: MCP first, one domain layer).
const FRONTEND_IMPORTS = {
  patterns: [{ group: ["@/backend/*", "**/backend/*"], message: "The frontend imports the backend only through @/backend (backend/index.ts)." }],
};
const BACKEND_IMPORTS = {
  paths: ["next", "react", "react-dom"].map((name) => ({ name, message: "backend/ is framework-free." })),
  patterns: [
    { group: ["next/*", "react/*", "react-dom/*", "next-app-kit/next", "next-app-kit-ui"], message: "backend/ is framework-free." },
    { group: ["@/app/*", "@/proxy", "**/app/*"], message: "backend/ never imports the frontend." },
    { group: ["@/backend", "@/backend/*"], message: "Inside backend/, use relative imports." },
  ],
};
// Only backend/db.ts and backend/stations.ts talk to the database (conventions: one data layer).
const DATA_LAYER = {
  paths: [...BACKEND_IMPORTS.paths, { name: "kysely", allowTypeImports: true, message: "Only backend/stations.ts talks to the database." }],
  patterns: [...BACKEND_IMPORTS.patterns, { group: ["next-app-kit/database"], allowTypeImports: true, message: "Only backend/db.ts opens the database." }],
};

export default defineConfig([
  ...nextVitals,
  ...nextTs,
  {
    files: ["app/**", "proxy.ts"],
    rules: { "no-restricted-imports": ["error", FRONTEND_IMPORTS] },
  },
  { files: ["backend/**"], rules: { "no-restricted-imports": ["error", BACKEND_IMPORTS] } },
  { files: ["backend/**"], ignores: ["backend/db.ts", "backend/stations.ts"], rules: { "no-restricted-imports": ["error", DATA_LAYER] } },
  // UI text comes from the copy modules (app/copy), never from JSX (conventions: language).
  { files: ["app/**/*.tsx"], rules: { "react/jsx-no-literals": ["error", { noStrings: false, ignoreProps: true }] } },
  globalIgnores([".next/**", "out/**", "build/**", "next-env.d.ts", "playwright-report/**", "test-results/**"]),
  // Last: Prettier does the layout, so no ESLint rule argues with it.
  prettier,
]);
