// Which language a request gets (conventions: language): the person's choice in the `lang` cookie, then the browser's Accept-Language by
// weight, then English. proxy.ts rewrites pages to /<lang>/…, and the kit's sign-in mail asks the same function.
export const LANGUAGES = ["en", "de"] as const;
export type Language = (typeof LANGUAGES)[number];
export const LANGUAGE_COOKIE = "lang";

export const isLanguage = (v: unknown): v is Language => typeof v === "string" && (LANGUAGES as readonly string[]).includes(v);

function cookie(header: string | null, name: string): string | null {
  for (const part of (header ?? "").split(";")) {
    const [k, ...v] = part.trim().split("=");
    if (k === name) return decodeURIComponent(v.join("="));
  }
  return null;
}

/** The languages the browser asks for, best first, by their primary tag (`de-AT` → `de`). */
function asked(acceptLanguage: string | null): string[] {
  return (acceptLanguage ?? "")
    .split(",")
    .map((part, i) => {
      const [tag, ...params] = part.trim().split(";");
      const q = Number(params.find((p) => p.trim().startsWith("q="))?.trim().slice(2) ?? 1);
      return { tag: (tag ?? "").toLowerCase().split("-")[0] ?? "", q: Number.isFinite(q) ? q : 0, i };
    })
    .filter((a) => a.tag && a.q > 0)
    .sort((a, b) => b.q - a.q || a.i - b.i)
    .map((a) => a.tag);
}

export function languageOf(headers: Headers): Language {
  const chosen = cookie(headers.get("cookie"), LANGUAGE_COOKIE);
  if (isLanguage(chosen)) return chosen;
  return asked(headers.get("accept-language")).find(isLanguage) ?? "en";
}
