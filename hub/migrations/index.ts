import type { Migration } from "next-app-kit/migrations";
import { stations } from "./0001_stations";

// In order; a migration that has shipped is never edited (conventions: SQLite).
export const MIGRATIONS: Migration[] = [stations];
