import { switchHandler } from "next-app-kit/next";
import { isLanguage, LANGUAGE_COOKIE } from "@/shared/language";

// The language switch's form posts here; the choice goes into a cookie only the server reads.
export const { POST } = switchHandler({ field: "lang", cookie: LANGUAGE_COOKIE, allowed: isLanguage });
