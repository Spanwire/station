// npm run generate: writes openapi.json from the REST table; `--check` (CI) fails when the committed file differs.
import { openApiFile } from "next-app-kit/openapi";

const check = process.argv.includes("--check");
const current = await openApiFile({ root: process.cwd(), check });
if (!current) {
  console.error("openapi.json differs from the REST table: run `npm run generate` and commit it.");
  process.exit(1);
}
console.log(check ? "openapi.json is current" : "openapi.json written");
