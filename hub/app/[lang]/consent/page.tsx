import { headers } from "next/headers";
import { redirect } from "next/navigation";
import { consentView, type Query } from "next-app-kit/account";
import { AccountLook, ConsentPage } from "next-app-kit-ui";
import { auth, APP_NAME, SIGN_IN_PAGE } from "@/backend";
import { languageIn } from "@/app/copy";
import { LOOK } from "@/app/look";

// Better Auth sends the signed-in person here, during an MCP client's or a script's OAuth sign-in, with the client in a signed query.
export default async function Consent({ params, searchParams }: { params: Promise<{ lang: string }>; searchParams: Promise<Query> }) {
  const h = await headers();
  const lang = languageIn((await params).lang);
  const shown = await consentView(h, await searchParams, { auth: await auth(), signInPage: SIGN_IN_PAGE });
  if ("redirect" in shown) redirect(shown.redirect);
  return (
    <main className="mx-auto flex w-full max-w-md flex-col gap-4">
      <AccountLook lang={lang} look={LOOK}>
        <ConsentPage appName={APP_NAME} view={shown.view} />
      </AccountLook>
    </main>
  );
}
