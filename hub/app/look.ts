import type { Look } from "next-app-kit-ui";

// The hub's look: class names by what they are for, for the kit's cards and the hub's own. Tailwind scans this file, not the kit.
export const LOOK: Look = {
  heading: "text-2xl font-semibold tracking-tight",
  panel: "rounded-xl border border-stone-200 bg-white p-5 shadow-sm dark:border-stone-700 dark:bg-stone-900",
  title: "text-lg font-semibold",
  intro: "text-sm text-stone-600 dark:text-stone-300",
  list: "divide-y divide-stone-200 dark:divide-stone-700",
  row: "flex flex-wrap items-center justify-between gap-3 py-3",
  detail: "text-sm text-stone-600 dark:text-stone-300",
  fields: "flex flex-wrap items-end gap-3",
  label: "flex flex-col gap-1 text-sm font-medium",
  field:
    "rounded-lg border border-stone-300 bg-white px-3 py-2 text-base focus:outline-none focus-visible:ring-2 focus-visible:ring-teal-600 dark:border-stone-600 dark:bg-stone-950",
  button:
    "rounded-lg border border-stone-300 px-4 py-2 font-medium hover:bg-stone-100 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-teal-600 disabled:opacity-50 dark:border-stone-600 dark:hover:bg-stone-800",
  primary:
    "rounded-lg bg-teal-700 px-4 py-2 font-medium text-white hover:bg-teal-800 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-teal-600 disabled:opacity-50",
  link: "text-teal-800 underline underline-offset-2 hover:text-teal-950 dark:text-teal-300",
  note: "text-sm text-stone-600 dark:text-stone-300",
  error: "rounded-lg bg-red-50 px-3 py-2 text-red-800 dark:bg-red-950 dark:text-red-200",
  token: "block break-all rounded bg-stone-100 px-2 py-1 font-mono text-sm dark:bg-stone-800",
  dialog: "rounded-xl border border-stone-200 bg-white p-5 shadow-xl backdrop:bg-black/40 dark:border-stone-700 dark:bg-stone-900",
  body: "my-3",
  actions: "flex justify-end gap-3",
  cancel:
    "rounded-lg border border-stone-300 px-4 py-2 font-medium hover:bg-stone-100 focus-visible:outline-2 focus-visible:outline-teal-600 dark:border-stone-600",
  confirm: "rounded-lg bg-red-700 px-4 py-2 font-medium text-white hover:bg-red-800 focus-visible:outline-2 focus-visible:outline-red-600",
  stack: "flex flex-col gap-3",
};

export const FRAME = "mx-auto flex min-h-dvh max-w-5xl flex-col gap-6 px-4 py-6";
