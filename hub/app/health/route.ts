import { healthHandler } from "next-app-kit/next";
import { app } from "@/backend";

// What Docker's health check waits for: the app opened (its settings hold) and its database answers.
export const { GET } = healthHandler(async () => (await app()).db.answers());
