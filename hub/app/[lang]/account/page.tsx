import { headers } from "next/headers";
import { redirect } from "next/navigation";
import { accountData } from "next-app-kit/account";
import { AccountLook, Assistants, Passkeys, Profile, Sessions, Tokens } from "next-app-kit-ui";
import { auth, SIGN_IN_PAGE } from "@/backend";
import { copyFor, languageIn } from "@/app/copy";
import { LOOK } from "@/app/look";
import * as actions from "./actions";

// A person's own page: the kit's cards in the hub's look. Opens with a session of any age (accountData never needs a fresh one).
export default async function AccountPage({ params }: { params: Promise<{ lang: string }> }) {
  const account = await accountData(await headers(), await auth());
  if (!account) redirect(`${SIGN_IN_PAGE}?next=/account`);
  const lang = languageIn((await params).lang);
  const { createToken, revokeToken, endConnection, refresh } = actions;
  const all = { createToken, revokeToken, endConnection, refresh };
  return (
    <main className="flex flex-col gap-4">
      <h1 className={LOOK.heading}>{copyFor(lang).accountTitle}</h1>
      <AccountLook lang={lang} look={LOOK}>
        <div className="grid gap-4">
          <Profile account={account} actions={all} />
          <Passkeys account={account} actions={all} />
          <Sessions account={account} actions={all} signInPage={SIGN_IN_PAGE} />
          <Assistants account={account} actions={all} endpoint="/mcp" />
          <Tokens account={account} actions={all} endpoint="/api/v1" />
        </div>
      </AccountLook>
    </main>
  );
}
