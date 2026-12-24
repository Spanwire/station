---
status: proposed
date: 2026-12-24
decision-makers: Marcel Bruckner
---

# A connected station reports its Claude login's usage, and only the numbers

## Context and Problem Statement

A person running many sessions needs to see how close each Claude login is to its 5-hour and 7-day limits, and a coordinator needs to stop sessions before a limit is hit (Spanwire #425). Every station runs its sessions under one Claude login, its configuration folder. Claude Code's `/usage` reads these figures from Anthropic's usage endpoint with that login's OAuth sign-in. The sign-in is a secret of the machine (V13): how does Spanwire get the figures without it?

## Decision Outcome

The station reads them itself and sends only the numbers. Every 5 minutes it reads the login's access token (`<configDir>/.credentials.json`, else on macOS the keychain item Claude Code keeps it in: `Claude Code-credentials`, with `-` and the first 8 hex digits of the folder's SHA-256 for a `CLAUDE_CONFIG_DIR`), asks `GET https://api.anthropic.com/api/oauth/usage` with it (`anthropic-beta: oauth-2025-04-20`), and puts `fiveHour` and `sevenDay` (`utilization`, `resetsAt`) and when it read them into its snapshot's `claudeUsage` (`internal/usage`).

- The token goes only to Anthropic, in a header: never into a file, a log, an error or the wire. The station never refreshes it; Claude Code does, and a refresh here would rotate its sign-in.
- Only a connected station reads it: a presence-only or local station sends no snapshot and never touches the sign-in.
- A failed read keeps the last figures for 30 minutes, then reports none rather than an old figure. No sign-in (or an API key) reports none, and is no failing source.
- 5 minutes: the figures move slowly, the endpoint limits how often it is asked, and a 30-second snapshot carries the last reading.

### Consequences

- Good, because Spanwire shows and serves the figures (`listStations`, `list_stations`) without any secret leaving the machine.
- Bad, because the endpoint is the one `/usage` uses, not a documented API: if Anthropic changes it, the station reports none until it is updated.
