---
status: accepted
date: 2026-12-02
decision-makers: Claude, for Marcel Bruckner (to review)
---

# Station tokens are the hub's own records, not next-app-kit API tokens

## Context and Problem Statement

Each station signs in to the hub with a token. next-app-kit has API tokens, and its convention says what an app is missing goes into the kit. Should a station use a kit API token, a new kind of kit token, or a credential the hub keeps itself?

## Decision Drivers

- A station's token must work only for that station's routes, never for the rest of the API: the Mac's token must not start a root session on the coordinator through REST.
- A station must not drop off silently when a token expires.
- The first version must not wait on a kit release.

## Considered Options

- next-app-kit API tokens as they are.
- A new kind of token in next-app-kit (device tokens), released first.
- A station record in the hub with a hashed token.

## Decision Outcome

Chosen option: "a station record in the hub". Table `stations`: a name, the SHA-256 of a token `sta_` + 32 random bytes (base64url), created and revoked times, last seen. The token is shown once when the station is added. It is accepted only on `/api/station/*`, only for its station, never expires, and revoking it closes the station's stream at once.

Kit API tokens belong to a person, cover all of `/api/v1` and expire after at most 365 days, which fails the first two drivers. A station is a device of this product, like Spanwire's one token per agent, not a person's API access.

### Consequences

- Good, because a stolen station token can only pretend to be that station: report sessions and receive its commands.
- Bad, because the hub carries a small token check of its own next to the kit's. If the kit grows device tokens, this moves there and this ADR is superseded.
