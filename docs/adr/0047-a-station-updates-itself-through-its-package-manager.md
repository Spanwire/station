---
status: proposed
date: 2026-12-26
decision-makers: Marcel Bruckner
---

# A station updates itself through its package manager when Spanwire asks

## Context and Problem Statement

A station restarts by itself once its program was replaced (ADR 0042), but somebody still has to run `brew upgrade` or `apt-get install` on every machine. Spanwire already knows which stations are behind (https://github.com/Spanwire/spanwire/issues/476). How does a station bring itself up to date when its person asks for it there (https://github.com/Spanwire/station/issues/112, step 2 of https://github.com/Spanwire/spanwire/issues/473), without giving whoever holds the hub a way to run something on the machine?

## Decision Drivers

- The station is where boundaries are enforced (V13): it doesn't rely on what the hub sends being right.
- Never an action that takes a command or a path.
- What is installed is what the machine's owner already trusts: the package source set up when the station was installed, with its signatures.
- A restart loses no start, prompt or answer.

## Considered Options

- The package manager that installed the station runs with fixed arguments (chosen).
- The station downloads the release, checks it and swaps its own program: a second way to install with its own signature check, which the package manager would not know about.
- The hub names the version or the package: then whoever holds the hub chooses what runs on every machine, an old version with a known hole for example.

## Decision Outcome

Protocol 17 adds an action and two optional fields; a hub that doesn't know them ignores the fields and never sends the action.

- **`update`** has no arguments, and its type has no field. One that comes with any (a version, an address, a name) is refused. It only starts the update and answers at once; a second one while one runs is refused.
- **Which package manager** follows from where the station's own program file really lies, its links resolved: in Homebrew's `Cellar` or `Caskroom` folder of the package `station`, or a file that `dpkg -S` says is `spanwire-station`'s. Their programs come from their fixed places (`<prefix>/bin/brew`, `/usr/bin/apt-get`), not from PATH.
- **What runs**, as argument lists without a shell:
  - `brew update`, then `brew upgrade spanwire/tap/station`, with Homebrew's questions, clean-up and own updating off.
  - `apt-get update`, then `apt-get install --only-upgrade -y … spanwire-station`, non-interactive. A configuration file the administrator changed stays. needrestart is suspended, since it would restart this very station halfway.
  - Refreshing the lists may fail, as it does when another repository of the machine is broken; the second command decides.
- **Limits**: 7 minutes for both commands together, so that the restart (up to about two) fits in the 10 minutes Spanwire waits. At the limit the commands' process group gets SIGTERM and 10 seconds later SIGKILL. They write to a file, not to a pipe, so that they survive the station's own end.
- **`station.updates`** is `homebrew`, `apt` or `null`: the station can't, or its owner doesn't want it. It can't when it isn't installed with either, was installed with apt but doesn't run as root, runs as root with Homebrew (which refuses), or isn't run as a service at a released version (nothing would start the new one).
- **`station.lastUpdate`** says how the last one goes or went: `running`, `done` or `failed`, from which version, when, the error, and the package manager's last 20 lines (at most 2000 characters) without terminal codes, tokens, keys, and user names and passwords in addresses. It is kept in the data folder, so the new version reports it. A run that ends without an error but leaves the program as it was is `failed`: there was nothing newer.
- **Who**: only a connected station (ADR 0017). A presence-only one takes no such command and reports neither field. Not through the local door: whoever sits at the machine has the package manager.
- **The owner's switch**: on by default. `station install --no-updates`, or `"updates": false` in the configuration, turns it off; installing again keeps that, and `--no-updates=false` turns it on again. The administrator's file (ADR 0037) may name it, which replaces the configuration's; a file that can't be used turns it off. No confirmation on the machine (ADR 0025): that would need somebody at every machine, which is what this removes.

### The restart waits for what is on its way

ADR 0042 ends the station as a stop does. That let commands finish, but an ACP message that arrived during the stop was dropped without an answer, and a prompt's echo not posted yet, which tells Spanwire that the prompt arrived, could be missing. So the restart now goes through a gate:

- Everything on its way holds it: a command until its result was posted, an ACP message until its answer and what its session said so far were posted (at most 5 seconds for the latter), a request of the local door, and a running update.
- The watch closes the gate only when nothing holds it, and only then ends the station. Whatever comes in between is answered, `the station is restarting`, instead of dropped. A permission request the agent still waits on is asked again after the restart, as before.

### Consequences

- Good, because Spanwire can only say "now": what is installed comes from the source the owner set up, with that source's signatures.
- Good, because a hub that was taken over can at worst bring a station to the latest release.
- Bad, because it is on by default, so a station of an older version starts taking updates once it was updated by hand.
- Bad, because two stations on one machine share the package manager and its lock: asked at the same time, one of them may fail. Spanwire asks one after the other.
- Bad, because a station installed with apt that doesn't run as root can't update itself. It gets no rights for that.
- Neutral, because driven sessions run on in the supervisor, which keeps its old program until somebody restarts it (ADR 0042). Where no supervisor answers, the station holds the sessions itself and they end with its restart, as before.

### Confirmation

`internal/selfupdate`, `internal/renew` and `internal/station` test it with a fake `brew`, `dpkg` and `apt-get`; no test runs a real one. `internal/wire/protocol17_test.go` pins the wire with the hub's fixtures.
