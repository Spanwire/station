import { NextResponse, type NextRequest } from "next/server";
import { languageOf } from "@/shared/language";

// Every page is served from app/[lang]: the language is picked here (the cookie, then Accept-Language, then English) and added in a
// rewrite, never in the URL, so a shared link keeps working in either language (conventions: language).
export function proxy(req: NextRequest) {
  const lang = languageOf(req.headers);
  const url = req.nextUrl.clone();
  url.pathname = `/${lang}${req.nextUrl.pathname === "/" ? "" : req.nextUrl.pathname}`;
  const headers = new Headers(req.headers);
  headers.set("x-lang", lang);
  return NextResponse.rewrite(url, { request: { headers } });
}

export const config = {
  // Route handlers stay outside app/[lang]: the APIs, MCP, the sign-in's own routes, health, the language switch and Next's files.
  matcher: ["/((?!api/|mcp|\\.well-known/|health|language|events|_next/|favicon\\.ico|robots\\.txt).*)"],
};
