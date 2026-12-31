---
status: accepted
date: 2026-12-31
---

# The command line and its packages are spanwire

## Context

Spanwire ADR 0078 planned one command line with `spanwire station …` and kept `station` working. There are no users yet (https://github.com/Spanwire/spanwire/issues/715).

## Decision

"Station" stays the name of the thing in prose. Everything a person types or installs is `spanwire`: the binary and the apt package, the Homebrew cask (`spanwire-cli`; the Mac app's is `spanwire-app`), the service units (`spanwire`, `spanwire-sessions`), the configuration and state folders, the Go module and the repository (`Spanwire/cli`). The `STATION_*` environment variables are `SPANWIRE_*`; the station's token is `SPANWIRE_STATION_TOKEN`, since `SPANWIRE_TOKEN` is the API token `spanwire acp` reads.

No backwards compatibility: no `station` alias or link, no `spanwire station …`, no reading of old names.

The wire keeps the word: the `station` field, the `/station/v1/` paths.

## Consequences

Every station that exists is uninstalled with its old program and installed and paired again; none updates itself across the rename.
