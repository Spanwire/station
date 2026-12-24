---
status: accepted
date: 2026-12-23
decision-makers: Marcel Bruckner
---

# A station without a token pairs, and confirms who approved it

## Context and Problem Statement

`station install` took its token from `STATION_TOKEN`, which the person copied from Spanwire's Add station into a shell, so the token went through a clipboard and a shell history. Spanwire's ADR 0080 (#398) adds pairing in the shape of OAuth's device authorization grant (RFC 8628). The station asks for a pairing, prints a user code and a link, and polls until its person approves or refuses it in Spanwire. The approved answer carries the station's token and who approved it.

The code is short-lived, but it is shown on a screen. A code that leaks through a screen share, a screenshot, a pasted log or CI output can be approved by anyone signed in to Spanwire, into their own account. The machine would then run that person's sessions (RFC 8628, section 5.4). How does the station make sure it joins the account its person meant?

## Considered Options

- Take the token from any approval, as the device grant does in its plain form.
- Show who approved and confirm it before keeping the token: ask on a terminal, and without one require the command line to name who is expected.

## Decision Outcome

Chosen option: "show who approved and confirm it", because the code is the only thing tying the request to its person, and a leaked code would otherwise hand the machine to a stranger.

- **No token means pairing.** `station install` without `STATION_TOKEN` (or `--token`) pairs. `STATION_TOKEN` keeps working, for scripts and unattended installs. A `local` station never pairs: it has no hub (ADR 0017).
- **Checked before anything is sent.** Install checks every flag before it asks for a pairing, so nobody approves a station that can't be saved. It sends only the seven fields of Spanwire's fixture: local name, hostname, OS, version, roots, start folder and boundary. If any of them holds a control, format or bidi character or a line separator, the station stops and sends nothing, because Spanwire refuses such text.
- **Who must approve, and how the station confirms.** The approved answer says who approved (`approvedBy`: the handle, and the organization the station is for, or none for the person's own account). The station checks that text the same way and prints it.
  - On a terminal it asks y/N, default no.
  - Without a terminal it keeps the token only when `--expect-org` and/or `--expect-handle` name who is expected and match.
  - `--expect-org` matches the organization's id only, never its name: names aren't unique in Spanwire, and anyone can name an organization of their own the same.
- **A refusal drops the token.** A no, a mismatch, a missing or unshowable `approvedBy`, a refused or expired pairing, or Ctrl-C saves nothing and exits non-zero. The token from an approval the station didn't take is thrown away, and the station made in the approver's account stays offline until it is revoked there.
- **Before the folders.** Pairing runs before ADR 0025's checks, so the person confirms who approved before the folder dialog asks for a wider root. Those checks (an install inside a session the station started, a token another station holds, the folder dialog) then see the paired token before anything is written. The session check also runs before the pairing, so nobody approves in vain. A refusal there drops the paired token too.
- **The default station pairs as `default`.** Spanwire needs a local name. The default station has none, so it pairs as `default`, the name its local door uses.
- **The token stays out of sight.** It is stored where a `STATION_TOKEN` token is, and never printed, logged or put into an error.

### Consequences

- Good, because the token never passes through a clipboard, a page or a shell history.
- Good, because a leaked code can't silently pair the machine into someone else's account.
- Bad, because an unattended install that pairs must name the organization's id or the handle in advance. Otherwise it uses `STATION_TOKEN`, as before.
- Bad, because a refused approval leaves an offline station in the approver's account until it is revoked.

### Confirmation

`station/cmd/station/pair_test.go` covers:

- pending, slow_down, approved, refused and expired;
- 429 on the start and on a poll;
- the requests' headers and bodies;
- y, n and Enter on a terminal; no terminal without an expectation;
- a mismatched handle or organization, an organization's name, and an organization of the same name with another id;
- hidden text in what is sent and in who approved;
- Ctrl-C;
- install end to end, with the token in no output.

`internal/wire` tests every pairing fixture against a copy of Spanwire's.

## More Information

Spanwire ADR 0080 (stations pair with a code), ADR 0017 (boundaries), ADR 0025 (a station's folders are added on its machine), RFC 8628 (OAuth 2.0 Device Authorization Grant), Spanwire #398.
