---
status: proposed
date: 2026-12-26
decision-makers: Marcel Bruckner
---

# No page, no Ansible: station install takes a set-up key

## Context and Problem Statement

`station install` takes its token from a pairing, where a person approves a code in Spanwire (ADR 0029), from `STATION_TOKEN`, where a person copies a token from Spanwire's Add station into a shell, or from the configuration it replaces. The Ansible role (ADR 0049) automates the second for many machines. But a machine with one set-up key — the one Spanwire's Add station gives for exactly this — should get its own station and token with nobody at a page and no Ansible role. How does install take that key without leaking it, and prove on the next install that the station is still its own?

## Decision Drivers

- The key and the token stay out of sight: in no command line, output, log, error or file of the station's own.
- Installing again must not ask Spanwire for a new token while the kept token works, and must not add a second station.
- A lost answer must be retried safely: the station proves it is its own without the person carrying anything.

## Considered Options

- Pairing with the person at the page (ADR 0029): needs a person and a screen.
- `STATION_TOKEN` copied from the page: the token goes through a clipboard and a shell history, which ADR 0029 moved away from.
- An Ansible role (ADR 0049): for many machines, and it still needs a token from somewhere.
- A set-up key exchanged for the station's own token, proved by an install secret the station makes and keeps (chosen).

## Decision Outcome

Chosen: "a set-up key, exchanged for a token, proved by an install secret", because one machine with one key should need neither a person at a page, nor a clipboard, nor a role.

- **The key comes from the environment or stdin, never from an argument.** `STATION_SET_UP_KEY`, or `--setup-key -` reading one line from stdin (as `readToken` reads a token); any other value of the flag is refused, for the key would stay in the shell's history and show in the process list. Install checks the key and the token before anything is sent: a key next to `--token` or `STATION_TOKEN` is refused with an error saying which one to leave out. The key is in the Authorization header of the set-up call alone — in no output, log, error or file.
- **A kept token is kept.** Installing again does not call set-up while the configuration's token works; the key is used only when Spanwire answers that token with 401. Then the station is set up again with the same secret, the renewed token is saved in its place, and the station's first contact is retried.
- **The install secret proves the station is its own.** `swinst_` plus 32 random bytes (crypto/rand, base64url without padding), made once per installation and written to disk before the first set-up call goes out — mode 0600, in a file beside the configuration (`station.json` beside `station.secret`), saved the way the configuration is saved — and read again by the next one. Never derived from a machine id: two installations on one machine each make their own secret. `uninstall` removes it wherever it removes the token, and `--keep-config` keeps both.
- **The name the station gets in Spanwire.** The first label of this machine's name, or `--station-name`. Checked by pairing's name rule — no control, format or bidi character, no line separator — before anything is sent and before a secret is made.
- **What Spanwire answers.** 200: the token is stored as a `STATION_TOKEN` token is, and the output says Spanwire added or renewed the station. 401 (the key adds no station) and 409 (the name is taken and this machine can't prove it is its own): Spanwire's error text is what the person reads, nothing is installed, and the call is not sent again. 429: install waits out `Retry-After`, giving up after ten minutes of waiting in total. No answer, a network error or a 5xx: install asks again with the same secret, a few times, with a growing pause — the secret is what makes that safe.
- **A local station never takes a key** (ADR 0017): it never connects. `--expect-org` and `--expect-handle` refuse a key too: they check who approves a pairing, and with a set-up key there is none.
- **The request carries exactly the four fields Spanwire's fixture names** — the install secret, the station name, the installation's name, the start directory — and the answer's token must be a station token (`sta_…`) or the client refuses it. No new dependency.

### Consequences

- Good, because a machine with one key gets its own station and token with nobody at a page and no Ansible role.
- Good, because installing again renews the same station: the secret, not the key, ties the machine to its station, so a lost answer or a revoked token costs nothing to retry.
- Good, because the key never touches a command line, a shell history, the process list or an output.
- Bad, because the set-up key is as powerful as the token it buys: anyone holding it can add stations to the account. It lives where `STATION_TOKEN` lives — the environment, or a terminal — and the station never stores it.
- Bad, because a 409 leaves the install secret on disk before Spanwire knows the station: the next attempt proves the station is its own again, but the secret exists from the first refused install on.

### Confirmation

`station/cmd/station/set-up_test.go` covers, against a fake Spanwire:

- the first install: what the call carries, the token saved, "added" printed, services installed;
- the second install keeping the token, Spanwire not called for set-up;
- a kept token refused (401) setting the station up again and saving the renewed token, with the same secret;
- 409 installing nothing, Spanwire's error text shown, the call not sent again;
- a lost answer and a server error asking again with the same secret, with the growing pause;
- 429 waiting out `Retry-After`, and giving up after ten minutes of waiting;
- the key beside `STATION_TOKEN` or `--token` refused before anything is sent;
- the local boundary and the expectation flags refusing the key;
- an unshowable station name refused before a secret is made;
- the secret on disk, mode 0600, when the call arrives — and it is the one the call carries;
- the key and the secret in no output and in no file;
- uninstall removing the secret;
- two installations on one machine each making their own secret.

`internal/hub` covers the client (one attempt per call, 401/409/429, the `sta_` prefix on the answer's token, the key only in the Authorization header) and `internal/wire` tests every set-up fixture against a copy of Spanwire's.

## More Information

Spanwire #483 (the set-up key), ADR 0029 (a station without a token pairs), ADR 0049 (an Ansible role in this repository sets up stations), ADR 0017 (boundaries), ADR 0037 (a set-up tool manages a station with a file only root writes).
