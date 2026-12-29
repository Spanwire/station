---
status: proposed
date: 2026-12-29
decision-makers: Marcel Bruckner
---

# A push asks for main as a whole word

## Context and Problem Statement

ADR 0036 asks for a push that names `main` or `master` anywhere in its text, so a push of `maintenance`, `fix-mainline` or `masterplan` asks too, though it touches neither branch (#185). How does a push to `main` or `master` still ask, in every form, while a branch that only holds one inside a longer word runs without asking?

## Considered Options

- A whole word only (chosen): ask when a space, tab, `/` or a quote comes before `main` or `master`, and it ends the command or is followed by a space, tab, quote, `~` or `^`.
- Keep `*main*` and `*master*`: every form asks, but ordinary branch names wait for an answer.
- An exact branch argument only: a form such as `refs/heads/main` or `"main"` would run without asking.

## Decision Outcome

This changes ADR 0036 in one sentence: "A branch whose name holds `main` or `master` asks too" becomes "only a whole-word `main` or `master` asks". The rest of ADR 0036 stays. `openCodeCommandAsks` no longer holds `git push *main*` and `git push *master*`; it generates `git push *` plus a before, the word and an after, for `main` and `master`, every before in `" "`, tab, `/`, `"` and `'`, and every after in end, `" *"`, tab, `"`, `'`, `~` and `^`. The generated patterns take the place of the two removed ones, behind `bin/task run` as the other asks are. `git push *HEAD*`, `git push *@*`, `git push *:*` and all other asks are unchanged.

### Consequences

- Good, because a branch such as `spanwire-108-domain-knows-no-door`, `maintenance` or `masterplan` pushes without waiting, while `main` and `master` ask bare, quoted, under `refs/heads/`, with further arguments, or behind `bin/task run`.
- Bad, because the whole word is told by its form only, as the other rules are: a `main` or `master` in a form the delimiters do not name still runs. Branch protection on the server stays the boundary for main.

### Confirmation

`TestOpenCodeRules` in `internal/driver`: allows for `spanwire-108-domain-knows-no-door`, `maintenance`, `fix-mainline` and `masterplan`, also behind `bin/task run`; asks for `"main"`, `'master'`, `refs/heads/master`, `main --tags`, `"refs/heads/main"`, a tab before `main`, and `master` behind `bin/task run`.
