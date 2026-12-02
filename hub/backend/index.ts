// What the frontend (app/, proxy.ts) may use of the backend; nothing imports deeper (eslint.config.mjs).
export { app, auth, APP_NAME, SIGN_IN_PAGE, type App } from "./app";
export { PREFIX } from "./config";
