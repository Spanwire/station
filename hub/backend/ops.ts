// The REST operations under /api/v1, each mirroring an MCP tool of tools.ts (checkOpsMirrorTools).
import type { Op } from "next-app-kit/rest";
import { API_TOKEN_PREFIX } from "./config";

export const OPEN_API = {
  title: "Spanwire Station API",
  version: "0.1.0",
  description: "The Claude Code sessions on every server that runs a station: list them, start one, stop one, clean up. Mirrors the MCP tools.",
  bearer: `An API token (${API_TOKEN_PREFIX}…), made on the account page, or an OAuth access token for /api/v1.`,
};

export const ops: Op<null>[] = [];
