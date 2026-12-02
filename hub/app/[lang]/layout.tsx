import type { Metadata } from "next";
import Link from "next/link";
import type { ReactNode } from "react";
import { copyFor, languageIn } from "@/app/copy";
import { FRAME } from "@/app/look";
import { LanguageSwitch } from "@/app/parts/LanguageSwitch";
import "../globals.css";

export async function generateMetadata({ params }: { params: Promise<{ lang: string }> }): Promise<Metadata> {
  const t = copyFor((await params).lang);
  return { title: t.appName, description: t.tagline };
}

// The root layout: the language is the [lang] segment proxy.ts rewrote the request to; no URL carries it.
export default async function Layout({ children, params }: { children: ReactNode; params: Promise<{ lang: string }> }) {
  const lang = languageIn((await params).lang);
  const t = copyFor(lang);
  return (
    <html lang={lang}>
      <body>
        <div className={FRAME}>
          <header className="flex flex-wrap items-center justify-between gap-3">
            <Link href="/" className="text-lg font-semibold">
              {t.appName}
            </Link>
            <LanguageSwitch lang={lang} />
          </header>
          {children}
        </div>
      </body>
    </html>
  );
}
