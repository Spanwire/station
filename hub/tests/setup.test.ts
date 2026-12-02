import { tmpdir } from "node:os";
import { expect, test } from "vitest";
import { checkPeers } from "next-app-kit/testing";
import { configFrom } from "@/backend/config";

test("with nothing set, a test's data directory is a temporary one, not the default", () => {
  expect(configFrom(process.env).dataDir.startsWith(tmpdir())).toBe(true);
});

test("next-app-kit's peers are at its versions", () => checkPeers());
