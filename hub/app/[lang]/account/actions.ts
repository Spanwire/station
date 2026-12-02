"use server";

// The account page's server actions. The kit asks for the session in each; the app revalidates its page.
import { revalidatePath } from "next/cache";
import { headers } from "next/headers";
import * as account from "next-app-kit/account";
import { auth } from "@/backend";

export async function refresh() {
  revalidatePath("/account");
}

export async function createToken(input: account.NewToken) {
  const result = await account.createToken(await headers(), await auth(), input);
  await refresh();
  return result;
}

export async function revokeToken(id: string) {
  const result = await account.revokeToken(await headers(), await auth(), id);
  await refresh();
  return result;
}

export async function endConnection(id: string) {
  const result = await account.endConnection(await headers(), await auth(), id);
  await refresh();
  return result;
}
