// The hub's log: pino, structured, English; never a token, a prompt or a person's details (conventions: Next.js app).
import pino from "pino";

export const logger = (level: string) => pino({ level, base: { app: "station-hub" } });
