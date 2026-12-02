import { headers } from "next/headers";
import Link from "next/link";
import { copyFor } from "@/app/copy";
import { FRAME, LOOK } from "@/app/look";
import { languageOf } from "@/shared/language";
import "./globals.css";

// An address no route matches: the root layout sits in [lang], so this page brings its own <html>.
export default async function GlobalNotFound() {
  const lang = languageOf(await headers());
  const t = copyFor(lang);
  return (
    <html lang={lang}>
      <body>
        <main className={FRAME}>
          <h1 className={LOOK.heading}>{t.notFoundTitle}</h1>
          <p>{t.notFoundText}</p>
          <Link className={LOOK.link} href="/">
            {t.home}
          </Link>
        </main>
      </body>
    </html>
  );
}
