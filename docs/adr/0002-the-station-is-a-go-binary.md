---
status: accepted
date: 2026-12-02
decision-makers: Marcel Bruckner
---

# The station is a Go binary

## Context and Problem Statement

The station runs on servers and Macs, including other companies' servers once Station is sold. It inspects processes, reads and watches files, runs `claude`, `tmux`, `git` and `gh`, and talks to the hub over HTTPS. What should it be written in?

## Decision Drivers

- Download one file, register it as a service, done: nothing to install first.
- Linux and macOS, amd64 and arm64.
- Good at processes, files and long-lived HTTP connections.

## Considered Options

- Go
- TypeScript compiled into one binary (Bun or Node single-executable)
- Python with `uv`

## Decision Outcome

Chosen option: "Go". One small static binary per platform, cross-compiled in CI; `fsnotify` for watching on both systems; the standard library for the rest.

### Consequences

- Good, because installing is copying one file; systemd and launchd run it as is.
- Good, because the station shares almost nothing with the hub except the wire, and the wire is pinned by shared fixtures (`testdata/wire/`) that both sides test against.
- Bad, because Go is new in Marcel's stack: the engineering conventions cover TypeScript and Python only. A stack page for Go follows once the station has proven itself.
- Bad, because the hub's types and the station's types are written twice; the fixtures keep them in step.
