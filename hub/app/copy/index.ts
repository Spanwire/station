import { isLanguage, type Language } from "@/shared/language";
import { de } from "./de";
import { en, type Copy } from "./en";

const COPY: Record<Language, Copy> = { en, de };

/** The words of a page whose `[lang]` segment the proxy set; anything else gets English. */
export const copyFor = (lang: string): Copy => COPY[isLanguage(lang) ? lang : "en"];
export const languageIn = (lang: string): Language => (isLanguage(lang) ? lang : "en");
export type { Copy };
