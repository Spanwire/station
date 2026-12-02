import { headers } from "next/headers";
import Link from "next/link";
import { personOf } from "next-app-kit/signin";
import { auth, SIGN_IN_PAGE } from "@/backend";
import { copyFor } from "@/app/copy";
import { LOOK } from "@/app/look";

// The start page; the sessions of every station come here with the page (Task 8).
export default async function Home({ params }: { params: Promise<{ lang: string }> }) {
  const t = copyFor((await params).lang);
  const person = await personOf(await headers(), await auth());
  return (
    <main className="flex flex-col gap-4">
      <h1 className={LOOK.heading}>{t.tagline}</h1>
      {person ? (
        <p className="flex flex-wrap gap-3">
          <span>{t.signedInAs(person.email)}</span>
          <Link className={LOOK.link} href="/account">
            {t.account}
          </Link>
        </p>
      ) : (
        <p className="flex flex-wrap gap-3">
          <span>{t.notSignedIn}</span>
          <Link className={LOOK.link} href={`${SIGN_IN_PAGE}?next=/`}>
            {t.signIn}
          </Link>
        </p>
      )}
    </main>
  );
}
