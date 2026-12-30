---
status: proposed
date: 2026-12-29
decision-makers: Marcel Bruckner
---

# More ordinary commands run in the work mode

## Context and Problem Statement

ADR 0036's work mode runs the commands on its list without asking and every other command asks, so ordinary steps of a task wait on the person's answer (#216): updating submodules, merging and comparing with the main branch, setting the name and the email a commit carries, generating code, and running prettier, eslint and vitest. How does the list grow so the work runs, while a command that reaches the person's own configuration or runs a project's install scripts keeps asking?

## Considered Options

- Add the ordinary commands to the list, and make an option after `git config user.name` or `user.email` ask (chosen): git takes options after the value, so `git config user.name x --global` would change the person's own configuration, and `--file`, `-f` or `--unset` another file or a key of their choice.
- Add `git clone` and `npm ci` too: together they would run a cloned repository's install scripts unasked, so they stay off the list and ask as any command off it.
- Add all of `git config`: any key could be set, hooks among them, so only the name and the email are on the list, and an option after them asks.

## Decision Outcome

This changes ADR 0036 in one sentence: the work mode's list also holds `git submodule update`, `git merge`, `git merge-base`, `git config user.name`, `git config user.email`, `npm run generate`, and `npx prettier`, `npx eslint` and `npx vitest`. The rest of ADR 0036 stays. `openCodeCommandAsks` generates, for `git config user.name` and `git config user.email`, behind `bin/task run` as the other asks are, a pattern for every dash that starts a word: right after the key, whose space comes before it, and after any space, tab, double quote, single quote, backslash, brace or comma. So an option after the name or the email asks — quoted, tabbed, escaped or brace-written included, since git takes options after the value — while a hyphen inside a word (`a-b@example.com`) does not. `git clone` and `npm ci` are not added: together they would run a cloned repository's install scripts unasked, so they ask as any command off the list. Changed by ADR 0063: a task's session works in a folder of its own, and `git clone` of an https address alone and `npm ci` alone run unasked there; the risk is recorded in that ADR. A brace expansion asks, since it writes options that the patterns above don't see.

### Consequences

- Good, because a task updates its submodules, merges and compares with main, commits under the person's name and email, generates code and runs the project's formatter, linter and tests without waiting.
- Good, because the person's own git configuration stays out of a session's reach: an option after `git config user.name` or `user.email` asks, and a cloned repository's install scripts run only with an answer.
- Bad, because an option is told by its form only, as ADR 0060 tells a whole word: a value that holds a space and a hyphen (`git config user.name "Some - One"`) asks though it changes nothing.
- Bad, because the patterns read the command's text, so they guard against a mistake and not against a command written to get past them, as ADR 0036 says of the push rules.
- Bad, because a task that begins by cloning a repository waits for an answer there; that is the price of the install scripts not running unasked.

### Confirmation

`TestOpenCodeRules` in `internal/driver`: allows for `git submodule update --init --recursive`, `git merge origin/main`, `git merge-base origin/main HEAD`, `git config user.name "Some One"`, `git config user.email a@example.com`, `git config user.email a-b@example.com`, `git config user.name`, `npm run generate`, `npx prettier --write a.ts`, `npx eslint a.ts` and `npx vitest run a.test.ts`; asks for `git clone https://github.com/a/b`, `npm ci`, `npx cowsay hi`, `git config core.hooksPath x`, `git config user.name x --global`, `git config user.email x -f y`, `git config user.name --unset`, `git config user.name x "--global"`, `git config user.name x '--global'`, `git config user.name "--unset"`, a tab before `--global`, `git config user.name x \--global`, `git config user.name x {--global,}` and `git config user.name x {y,--global}`.
