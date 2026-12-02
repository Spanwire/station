// The image's entrypoint: gives up root before the server starts (next-app-kit/entrypoint), so the files on the /data bind mount belong to
// the host's user (PUID/PGID, else the folder's owner, else 1000). A Node script, because the image has no shell.
import { dropRoot } from "next-app-kit/entrypoint";

dropRoot();
await import("./server.js");
