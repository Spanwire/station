// Station records (ADR 0003): a name and the SHA-256 of a token `sta_` + 32 random bytes (base64url). The token is returned once, when the
// station is made, and never stored. It is valid only on /api/station/*, only for its station, never expires, and stops when revoked.
import { createHash, randomBytes, randomUUID } from "node:crypto";
import { conflict, invalid, notFound, ok, type Outcome } from "next-app-kit/outcome";
import type { StationDb, StationsTable } from "./db";
import { problemOf, stationName } from "./fields";

export const STATION_TOKEN_PREFIX = "sta_";

export type Station = { id: string; name: string; createdAt: string; revokedAt: string | null; lastSeenAt: string | null };

const hash = (token: string) => createHash("sha256").update(token, "utf8").digest("hex");
const station = (r: StationsTable): Station => ({ id: r.id, name: r.name, createdAt: r.created_at, revokedAt: r.revoked_at, lastSeenAt: r.last_seen_at });

const live = (db: StationDb) => db.exec.q.selectFrom("stations").selectAll().where("revoked_at", "is", null);
const byId = (db: StationDb, id: string) => db.exec.first(db.exec.q.selectFrom("stations").selectAll().where("id", "=", id));
const nameInUse = (db: StationDb, name: string, except?: string) => {
  const row = db.exec.first(live(db).where("name", "=", name));
  return row !== undefined && row.id !== except;
};

/** Makes a station; its token is in the answer and nowhere else. */
export function createStation(db: StationDb, name: string, now = new Date()): Outcome<{ station: Station; token: string }> {
  const parsed = stationName.safeParse(name);
  if (!parsed.success) return invalid(problemOf(parsed.error));
  return db.transaction(() => {
    if (nameInUse(db, name)) return conflict(`A station named ${name} exists already. Pick another name, or revoke that one first.`);
    const token = STATION_TOKEN_PREFIX + randomBytes(32).toString("base64url");
    const row: StationsTable = { id: randomUUID(), name, token_hash: hash(token), created_at: now.toISOString(), revoked_at: null, last_seen_at: null };
    db.exec.run(db.exec.q.insertInto("stations").values(row));
    return ok({ station: station(row), token });
  });
}

/** Revokes a station's token for good; revoking it again keeps the first time. */
export function revokeStation(db: StationDb, id: string, now = new Date()): Outcome<Station> {
  return db.transaction(() => {
    const row = byId(db, id);
    if (!row) return notFound(`There is no station with the id ${id}.`);
    if (row.revoked_at) return ok(station(row));
    db.exec.run(db.exec.q.updateTable("stations").set({ revoked_at: now.toISOString() }).where("id", "=", id));
    return ok(station({ ...row, revoked_at: now.toISOString() }));
  });
}

/** The station in use whose token this is; null for any other string. */
export function stationByToken(db: StationDb, token: string): Station | null {
  if (!token.startsWith(STATION_TOKEN_PREFIX)) return null;
  const row = db.exec.first(live(db).where("token_hash", "=", hash(token)));
  return row ? station(row) : null;
}

/** The stations in use, by name. */
export const listStationRecords = (db: StationDb): Station[] => db.exec.all(live(db).orderBy("name")).map(station);

/** The station in use with this id. */
export function stationById(db: StationDb, id: string): Station | null {
  const row = db.exec.first(live(db).where("id", "=", id));
  return row ? station(row) : null;
}

export function renameStation(db: StationDb, id: string, name: string): Outcome<Station> {
  const parsed = stationName.safeParse(name);
  if (!parsed.success) return invalid(problemOf(parsed.error));
  return db.transaction(() => {
    const row = db.exec.first(live(db).where("id", "=", id));
    if (!row) return notFound(`There is no station with the id ${id}.`);
    if (nameInUse(db, name, id)) return conflict(`A station named ${name} exists already.`);
    db.exec.run(db.exec.q.updateTable("stations").set({ name }).where("id", "=", id));
    return ok(station({ ...row, name }));
  });
}

/** When the station was last heard from: its stream opened or closed, or it posted. */
export function markSeen(db: StationDb, id: string, at = new Date()): void {
  db.exec.run(db.exec.q.updateTable("stations").set({ last_seen_at: at.toISOString() }).where("id", "=", id));
}
