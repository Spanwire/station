import { expect, test } from "vitest";
import { languageOf } from "@/shared/language";

const h = (init: Record<string, string>) => new Headers(init);

test("the cookie wins, then Accept-Language by weight, then English", () => {
  expect(languageOf(h({ cookie: "x=1; lang=de", "accept-language": "en" }))).toBe("de");
  expect(languageOf(h({ "accept-language": "fr;q=1, de-AT;q=0.8, en;q=0.5" }))).toBe("de");
  expect(languageOf(h({ "accept-language": "en;q=0.4, de;q=0.9" }))).toBe("de");
  expect(languageOf(h({ cookie: "lang=fr", "accept-language": "fr" }))).toBe("en");
  expect(languageOf(h({}))).toBe("en");
});
