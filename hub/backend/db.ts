// The hub's own data: station.sqlite in DATA_DIR, next to the kit's auth.sqlite (conventions: SQLite, one file per concern). Only this
// file opens it and only stations.ts queries it (eslint.config.mjs).
import { openDatabase, type Database } from "next-app-kit/database";
import { MIGRATIONS } from "../migrations";

export type StationsTable = {
  id: string;
  name: string;
  token_hash: string;
  created_at: string;
  revoked_at: string | null;
  last_seen_at: string | null;
};

export type Tables = { stations: StationsTable };
export type StationDb = Database<Tables>;

/** Opens `<dir>/station.sqlite`, migrated. */
export const openStationDb = (dir: string): StationDb => openDatabase<Tables>(dir, "station.sqlite", MIGRATIONS);
