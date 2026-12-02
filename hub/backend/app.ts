// The hub's runtime: sign-in, the station records, the MCP tools and the REST operations that mirror them, opened once at the first
// request that needs it. It lives on globalThis because the stations' routes, /mcp, /api/v1 and the pages are separate bundles that must
// share one live picture of the stations (and so the kit is in serverExternalPackages, next.config.ts). Route files are one line each.
import { join } from "node:path";
import { once } from "next-app-kit";
import { mailTexts } from "next-app-kit/account";
import type { McpContext } from "next-app-kit/mcp";
import type { Op } from "next-app-kit/rest";
import { openAuth, signInFromEnv, type Auth, type SignInSettings } from "next-app-kit/signin";
import { API_TOKEN_PREFIX, configFrom, PREFIX, type Config } from "./config";
import { openStationDb, type StationDb } from "./db";
import { OPEN_API, ops } from "./ops";
import { tools } from "./tools";
import { languageOf } from "../shared/language";
import { logger } from "./log";

export const APP_NAME = "Spanwire Station";
export const VERSION = "0.1.0";

/** The app's sign-in page, given to openAuth (`pages.signIn`) and the one the consent page sends a stranger to. */
export const SIGN_IN_PAGE = "/sign-in";

export type RestApp = { auth: Auth; signIn: SignInSettings; ops: Op<null>[]; ctx: null; log: (line: string) => void; openApi: typeof OPEN_API };

export type App = {
  config: Config;
  auth: Auth;
  signIn: SignInSettings;
  db: StationDb;
  mcp: McpContext;
  rest: RestApp;
  log: (line: string) => void;
};

async function open(): Promise<App> {
  const config = configFrom(process.env);
  const pino = logger(config.logLevel);
  const log = (line: string) => pino.info(line);
  try {
    return await opened(config, log);
  } catch (e) {
    // /health answers 503 then; this line says why (a setting missing, the database unreadable).
    pino.error(`the hub did not start: ${e instanceof Error ? e.message : String(e)}`);
    throw e;
  }
}

async function opened(config: Config, log: (line: string) => void): Promise<App> {
  const signIn = signInFromEnv(process.env, { prefix: PREFIX, file: join(config.dataDir, "auth.sqlite"), appName: APP_NAME, log });
  const auth = await openAuth(signIn, { apiTokenPrefix: API_TOKEN_PREFIX, pages: { signIn: SIGN_IN_PAGE }, texts: mailTexts(APP_NAME), languageOf });
  const db = openStationDb(config.dataDir);
  const instructions = "Spanwire Station: the Claude Code sessions on every server that runs a station.";
  return {
    config,
    auth,
    signIn,
    db,
    log,
    mcp: { auth, signIn, tools, serverInfo: { name: "spanwire-station", version: VERSION }, instructions, log },
    rest: { auth, signIn, ops, ctx: null, log, openApi: OPEN_API },
  };
}

const shared = globalThis as typeof globalThis & { __stationHub?: () => Promise<App> };

/** The app, opened at the first call, once per process; a failed start is tried again at the next. */
export const app: () => Promise<App> = (shared.__stationHub ??= once(open));

export const auth = async () => (await app()).auth;
