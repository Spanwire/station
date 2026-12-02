// The hub's English words; every other language is typed as this module (conventions: language). Tool descriptions and guidance stay in
// the backend, in English.
export const en = {
  appName: "Spanwire Station",
  tagline: "The Claude Code sessions on all your servers.",
  accountTitle: "Account",
  account: "Account",
  signedInAs: (email: string) => `Signed in as ${email}`,
  signIn: "Sign in",
  notSignedIn: "Sign in to see your sessions.",
  language: "Language",
  languageNames: { en: "English", de: "Deutsch" },
  notFoundTitle: "Not found",
  notFoundText: "There is no page at this address.",
  home: "Back to the start",
};

export type Copy = typeof en;
