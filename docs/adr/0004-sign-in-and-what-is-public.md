---
status: accepted
date: 2026-12-02
decision-makers: Marcel Bruckner
---

# Sign-in through Authentik, email codes and passkeys for one person; the hub is public behind that gate

## Context and Problem Statement

Starting a session with a first request instructs a Claude that may run as root. The homelab dropped CloudCLI (its ADR-0306) because it published a root shell. Station has no shell, but the sign-in is what stands between the internet and every station.

## Decision Drivers

- Reachable from the phone and from claude.ai, which calls MCP connectors from the internet.
- As strong a gate as anything else Marcel publishes.
- Signing in again after the coordinator is rebuilt (its data is not backed up).

## Considered Options

- Public, behind Authentik at the proxy and the kit's sign-in for one allowed person.
- A stricter permission mode for sessions started from the hub.
- LAN or VPN only.

## Decision Outcome

Chosen option: "public, behind Authentik and the kit's sign-in". The kit's sign-in with Authentik as OpenID Connect provider, its email codes, and passkeys added once signed in; `STATION_ALLOWED_EMAILS` names one person. At the proxy, Authentik forward-auth guards the pages; `/mcp`, `/.well-known/*`, `/api/auth/*`, `/api/v1/*`, `/api/station/*` and `/health` skip it, because claude.ai, scripts and stations can't do a browser login: they are guarded by the kit's OAuth and tokens and by station tokens. Sessions start in auto mode (`--permission-mode auto`), as Marcel works.

### Consequences

- Good, because claude.ai, the phone and a Mac away from home all reach it.
- Bad, because whoever controls Marcel's Authentik account or mailbox can direct every station.
- Bad, because the station routes are a second way in that only a token guards (ADR 0003 keeps it to one station per token).
