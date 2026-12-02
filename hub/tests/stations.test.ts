import { readFileSync } from "node:fs";
import { join } from "node:path";
import { beforeEach, describe, expect, test } from "vitest";
import { openStationDb, type StationDb } from "@/backend/db";
import { createStation, listStationRecords, markSeen, renameStation, revokeStation, stationByToken, STATION_TOKEN_PREFIX } from "@/backend/stations";

let db: StationDb;
let n = 0;
beforeEach(() => {
  db = openStationDb(join(process.env.DATA_DIR!, `stations-${n++}`));
});

const made = (name: string) => {
  const o = createStation(db, name);
  if (!o.ok) throw new Error(o.message);
  return o.value;
};

describe("station tokens", () => {
  test("a new station's token is sta_ and 32 random bytes, and it verifies", () => {
    const { station, token } = made("coordinator");
    expect(token).toMatch(new RegExp(`^${STATION_TOKEN_PREFIX}[A-Za-z0-9_-]{43}$`));
    expect(stationByToken(db, token)).toMatchObject({ id: station.id, name: "coordinator", revokedAt: null });
    expect(made("macbook").token).not.toBe(token);
  });

  test("a wrong, empty or foreign token does not verify", () => {
    const { token } = made("coordinator");
    expect(stationByToken(db, `${token}x`)).toBeNull();
    expect(stationByToken(db, "")).toBeNull();
    expect(stationByToken(db, token.replace(/^sta_/, "stn_"))).toBeNull();
  });

  test("a revoked token does not verify, and revoking twice changes nothing", () => {
    const { station, token } = made("coordinator");
    const revoked = revokeStation(db, station.id, new Date("2026-12-02T21:00:00Z"));
    expect(revoked).toMatchObject({ ok: true, value: { revokedAt: "2026-12-02T21:00:00.000Z" } });
    expect(stationByToken(db, token)).toBeNull();
    expect(revokeStation(db, station.id, new Date("2026-12-03T00:00:00Z"))).toMatchObject({ ok: true, value: { revokedAt: "2026-12-02T21:00:00.000Z" } });
    expect(listStationRecords(db)).toEqual([]);
  });

  test("revoking a station that doesn't exist says so", () => {
    expect(revokeStation(db, "nope")).toMatchObject({ ok: false, reason: "not_found" });
  });

  test("the token is never stored in clear, only its SHA-256", () => {
    const { token } = made("coordinator");
    const rows = db.raw.prepare("SELECT * FROM stations").all() as Record<string, unknown>[];
    expect(JSON.stringify(rows)).not.toContain(token);
    expect(JSON.stringify(rows)).not.toContain(token.slice(STATION_TOKEN_PREFIX.length));
    expect(rows[0]!.token_hash).toMatch(/^[0-9a-f]{64}$/);
    db.raw.pragma("wal_checkpoint(TRUNCATE)");
    const file = readFileSync(db.raw.name);
    expect(file.includes(Buffer.from(token.slice(STATION_TOKEN_PREFIX.length)))).toBe(false);
  });
});

describe("station names", () => {
  test("names are unique among the stations in use", () => {
    made("coordinator");
    expect(createStation(db, "coordinator")).toMatchObject({ ok: false, reason: "conflict" });
  });

  test("a revoked station's name can be given to a new one", () => {
    const { station } = made("macbook");
    revokeStation(db, station.id);
    expect(createStation(db, "macbook")).toMatchObject({ ok: true, value: { station: { name: "macbook" } } });
  });

  test("a name is letters, digits, dots, dashes and underscores, at most 64", () => {
    for (const bad of ["", " ", "my mac", "a/b", "-lead", "x".repeat(65)]) expect(createStation(db, bad), bad).toMatchObject({ ok: false, reason: "invalid" });
    for (const good of ["mac", "coordinator-2", "ct_200", "Mac.local"]) expect(createStation(db, good).ok, good).toBe(true);
  });

  test("renaming keeps the token and refuses a name in use", () => {
    const { station, token } = made("coordinator");
    made("macbook");
    expect(renameStation(db, station.id, "macbook")).toMatchObject({ ok: false, reason: "conflict" });
    expect(renameStation(db, station.id, "ct200")).toMatchObject({ ok: true, value: { name: "ct200" } });
    expect(stationByToken(db, token)?.name).toBe("ct200");
  });
});

test("the list holds the stations in use, by name, with when each was last seen", () => {
  const b = made("macbook").station;
  made("coordinator");
  markSeen(db, b.id, new Date("2026-12-02T20:00:00Z"));
  expect(listStationRecords(db).map((s) => [s.name, s.lastSeenAt])).toEqual([
    ["coordinator", null],
    ["macbook", "2026-12-02T20:00:00.000Z"],
  ]);
});
