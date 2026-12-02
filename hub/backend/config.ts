// The hub's own settings. The kit reads the sign-in's (STATION_SECRET, STATION_ALLOWED_EMAILS, STATION_SMTP_*, STATION_OIDC_*), PUBLIC_URL
// and PORT itself. .env.example and docs/install.md list every one of them and change with this file.
export const PREFIX = "STATION";

/** API tokens of people (the account page's, for /api/v1); a station's own token is `sta_` (stations.ts). */
export const API_TOKEN_PREFIX = "stn_";

export type Config = {
  /** Where station.sqlite and auth.sqlite live. */
  dataDir: string;
  /** The station a new session starts on when none is named; unset: the only one online. */
  defaultStation: string | null;
  logLevel: string;
};

export function configFrom(env: Record<string, string | undefined>): Config {
  return {
    dataDir: env.DATA_DIR || ".data",
    defaultStation: env.STATION_DEFAULT?.trim() || null,
    logLevel: env.STATION_LOG_LEVEL?.trim() || "info",
  };
}
