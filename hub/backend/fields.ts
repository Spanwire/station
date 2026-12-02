// Every field a surface takes, listed once (conventions: one field list for every surface): its rule, its limit and what it means. The MCP
// tools (tools.ts), the REST operations (ops.ts) and the domain's own check (domain.ts) are built from these; a test asserts each surface
// takes the fields it should.
import * as z from "zod";

/** The most characters a first request may have; the station refuses more as well. */
export const PROMPT_MAX = 20_000;

export const stationName = z
  .string()
  .regex(/^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$/, "A station's name is 1 to 64 letters, digits, dots, dashes or underscores, starting with a letter or digit.")
  .describe("The station's name, as list_stations shows it (one per server, e.g. the server's hostname).");

export const fields = {
  station: stationName,
  prompt: z
    .string()
    .max(PROMPT_MAX, `The first request is longer than ${PROMPT_MAX} characters. Shorten it, or put the details in a file the session can read and name the file.`)
    .describe(`The session's first request, passed to Claude unchanged; at most ${PROMPT_MAX} characters. Without it, the session starts idle.`),
  name: z
    .string()
    .regex(/^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$/, "A session's name is 1 to 64 letters, digits, dots, dashes or underscores, starting with a letter or digit.")
    .describe("The session's name in claude.ai/code. Default: the station's hostname and four random hex digits."),
  sessionId: z.string().uuid("A session id is a UUID, as list_sessions shows it.").describe("The session's id, as list_sessions shows it (sessionId)."),
  confirm: z.boolean().describe("true to go ahead; without it, the call only says what it would do."),
  id: z.string().min(1).max(64).describe("The station's id."),
} as const;

/** The input of each domain operation, built from the fields above. */
export const inputs = {
  listSessions: z.object({ station: fields.station.optional() }),
  startSession: z.object({ prompt: fields.prompt.optional(), station: fields.station.optional(), name: fields.name.optional() }),
  stopSession: z.object({ station: fields.station, sessionId: fields.sessionId, confirm: fields.confirm.optional() }),
  cleanUp: z.object({ station: fields.station.optional(), confirm: fields.confirm.optional() }),
  addStation: z.object({ name: stationName }),
  revokeStation: z.object({ id: fields.id }),
} as const;

/** The first problem zod found, as a sentence for whoever called. */
export const problemOf = (e: z.ZodError): string => {
  const first = e.issues[0];
  if (!first) return "The input is not valid.";
  const where = first.path.length ? `${first.path.join(".")}: ` : "";
  return `${where}${first.message}`;
};
