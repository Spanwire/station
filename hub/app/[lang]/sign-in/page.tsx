import { headers } from "next/headers";
import { redirect } from "next/navigation";
import { signInView, type Query } from "next-app-kit/account";
import { AccountLook, SignInPage } from "next-app-kit-ui";
import { app, APP_NAME, SIGN_IN_PAGE } from "@/backend";
import { languageIn } from "@/app/copy";
import { LOOK } from "@/app/look";

// The kit's sign-in page (its heading included): a button per provider first (Authentik), then a passkey, then a code by mail.
export default async function SignIn({ params, searchParams }: { params: Promise<{ lang: string }>; searchParams: Promise<Query> }) {
  // Headers first: reading them makes the page render per request, so `next build` never opens the app.
  const h = await headers();
  const lang = languageIn((await params).lang);
  const { auth, signIn } = await app();
  const shown = await signInView(h, await searchParams, { auth, signIn, signInPage: SIGN_IN_PAGE });
  if ("redirect" in shown) redirect(shown.redirect);
  return (
    <main className="mx-auto flex w-full max-w-sm flex-col gap-4">
      <AccountLook lang={lang} look={LOOK}>
        <SignInPage appName={APP_NAME} view={shown.view} />
      </AccountLook>
    </main>
  );
}
