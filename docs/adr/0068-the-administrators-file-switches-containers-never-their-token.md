---
status: accepted
date: 2026-12-31
decision-makers: Marcel Bruckner
---

# The administrator's file switches containers, never their token

## Context

A station set up by Ansible could not run sessions in containers (ADR 0065): only `spanwire containers on`, run by a person, switched them on (https://github.com/Spanwire/spanwire/issues/712). Switching them on also keeps a Claude token, which must not be in the administrator's file (ADR 0037).

## Decision

- The file takes `containers`, `true` or `false`, and it holds over the configuration. `containers on` and `off` refuse to go against it. Podman is looked up on the service's PATH.
- A set-up tool passes no Claude token. The token belongs to the Spanwire user, who pastes it into their account, for every session they start (https://github.com/Spanwire/spanwire/issues/721).
- `true` on a station that can't run containers (set to approve, or Spanwire on this machine's own address) counts as a file that can't be used: no driven session starts.

## Considered Options

- The role passes the token to the station's command: unattended today, but the token would be the machine's and not the person's who starts the session.
- A second root-owned file for the token: the same, and a second place it lives.

## Consequences

- Until spanwire#721 is built, someone still pastes a token on each machine with `spanwire containers on`, and sessions there don't start before that.
- The role doesn't install Podman; without it no session starts.
- The role asks for station 0.33.0, also for those who don't set `station_containers`.
