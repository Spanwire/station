// The OpenAPI document of the REST table, as `npm run generate` writes it to openapi.json (next-app-kit/openapi loads this module).
import { openApiDocument } from "next-app-kit/rest";
import { OPEN_API, ops } from "./ops";

export const openApiFile = () => openApiDocument(ops, { ...OPEN_API, serverUrl: "/api/v1" });
