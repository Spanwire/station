import type { Migration } from "next-app-kit/migrations";

// The stations a hub knows: a name, the SHA-256 of its token (never the token), when it was added, revoked and last seen. A revoked
// station keeps its row as a record; its name is free again, so a server whose token was revoked can be added anew under the same name.
export const stations: Migration = {
  name: "0001_stations",
  sql: `
    CREATE TABLE stations (
      id TEXT PRIMARY KEY,
      name TEXT NOT NULL,
      token_hash TEXT NOT NULL UNIQUE,
      created_at TEXT NOT NULL,
      revoked_at TEXT,
      last_seen_at TEXT
    );
    CREATE UNIQUE INDEX stations_name_in_use ON stations (name) WHERE revoked_at IS NULL;
  `,
};
