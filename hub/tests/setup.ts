// Every test file keeps its data in a temporary directory of its own, never in the default DATA_DIR (conventions: tests keep their data in
// temporary directories). Set again before each test, so one that changed or deleted it doesn't leak into the next.
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { afterAll, beforeEach } from "vitest";

const dir = mkdtempSync(join(tmpdir(), "station-hub-test-"));
process.env.DATA_DIR = dir;
beforeEach(() => {
  process.env.DATA_DIR = dir;
});
afterAll(() => rmSync(dir, { recursive: true, force: true }));
