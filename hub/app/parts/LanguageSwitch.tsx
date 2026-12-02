import { copyFor } from "@/app/copy";
import { LANGUAGES, type Language } from "@/shared/language";

// A plain form: the kit's switchHandler (app/language/route.ts) keeps the choice in a cookie and sends the browser back.
export function LanguageSwitch({ lang }: { lang: Language }) {
  const t = copyFor(lang);
  return (
    <form method="post" action="/language" className="flex items-center gap-2 text-sm">
      <span id="language-label">{t.language}</span>
      <div role="group" aria-labelledby="language-label" className="flex gap-1">
        {LANGUAGES.map((l) => (
          <button
            key={l}
            type="submit"
            name="lang"
            value={l}
            lang={l}
            aria-pressed={l === lang}
            className="rounded-md px-2 py-1 aria-pressed:bg-stone-200 aria-pressed:font-semibold focus-visible:outline-2 focus-visible:outline-teal-600 dark:aria-pressed:bg-stone-800"
          >
            {t.languageNames[l]}
          </button>
        ))}
      </div>
    </form>
  );
}
