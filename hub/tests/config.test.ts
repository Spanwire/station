import { expect, test } from "vitest";
import { configFrom } from "@/backend/config";

test("defaults: .data, no default station, info", () => {
  expect(configFrom({})).toEqual({ dataDir: ".data", defaultStation: null, logLevel: "info" });
});

test("STATION_DEFAULT names the station a new session starts on", () => {
  expect(configFrom({ DATA_DIR: "/data", STATION_DEFAULT: " coordinator ", STATION_LOG_LEVEL: "debug" })).toEqual({
    dataDir: "/data",
    defaultStation: "coordinator",
    logLevel: "debug",
  });
});
