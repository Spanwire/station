---
status: proposed
date: 2026-12-26
decision-makers: Marcel Bruckner
---

# Station add installs a station on another machine over SSH

## Context and Problem Statement

Adding a machine takes a sign-in on it, the program, `station install` and, for a person, a pairing (ADR 0029). Marcel decided on 2026-12-25 to add machines over SSH, from the person's own computer and from the hub (#104 and Spanwire/spanwire#201). This is the first. How does one command do it without Spanwire holding a credential or doing more on the machine than the person agreed to?

## Decision Drivers

- The person's own SSH setup holds: config, agent, keys, `known_hosts`, host key checks.
- Nothing changes before the person saw it and said yes.
- Root is the person's to use, not the command's.
- What exists is reused: the packages, the release, `station install`, pairing.

## Considered Options

- An SSH library in the station: it would have to reimplement the person's configuration, agent and host key checks.
- The Ansible role (ADR 0049): needs Ansible and a token or set-up key.
- The person's `ssh` program, running there what a person would type (chosen).

## Decision Outcome

`station add <ssh host>` (`spanwire station add`) runs `ssh`, with no option that changes what it checks.

- **Options** are those of install that say what the station is: `--name`, `--start-dir`, `--root`, `--boundary`, and `--url` with `--allow-http`. `--url` defaults to the address of the default station on this computer. A new station needs `--start-dir`: a default such as the home folder would open more than anyone asked for.
- **It looks first** with a script that only reads: system, architecture, user, an existing station and its version, `claude` and whether it is signed in (`claude auth status`), systemd or a Mac's login, the folders. An unsupported system, no `claude` (install needs it), no systemd, a Mac nobody is signed in at, or a missing folder end it with a sentence.
- **It shows the commands and asks; the default is no.** It runs only on a terminal, and not inside a session a station started. An existing station is named with its version; installing again keeps what was not given, and the program there is not upgraded.
- **The program** comes, when `station` isn't there, from Homebrew on a Mac that has it, from the apt repository when the SSH user is root, and else from the latest release's archive into `~/.local/bin`, after its SHA-256 matches the release's `checksums.txt`.
- **Pairing is install's own**, run through `ssh -t`: link, code and the question who approved are on the person's terminal (ADR 0029). The command handles no token and no set-up key, and forwards neither from its environment.
- **The service runs as the user SSH signs in as.** The command never runs `sudo`. It tries `loginctl enable-linger` for that user, and if that is refused it ends with an error that names the `sudo` command, since the station would stop when the SSH session ends.
- **The end**: it waits for both services to run, says whether Spanwire took the first report, and whether Claude Code is signed in or how to sign in. It holds no sign-in to Spanwire, so it does not ask the hub whether the station is online.
- **Arguments** reach `ssh` as a vector. The other machine's login shell reads one line, so the script and every value are single-quoted; values with control characters or backslashes, and hosts that start with `-` or hold spaces, are refused.

### Consequences

- Good, because one command does it and Spanwire never sees a credential.
- Good, because a broken connection is mended by running it again: it looks at what is there.
- Bad, because a station from the archive does not update itself (ADR 0047). Where apt is there, the command says how to get it through apt.
- Bad, because the checksum is from the same release as the archive: it finds a damaged download, not a replaced release. Provenance (`SECURITY.md`) is not checked, since that needs the GitHub CLI.
- Bad, because `ssh` signs in several times; a person whose key asks each time is asked each time.
- Bad, because `claude` installed where a command over SSH doesn't look (beyond `~/.local/bin` and the Homebrew and `/usr/local` folders) is not found.

### Confirmation

`station/cmd/station/add_test.go`, against a fake `ssh` that runs the remote commands on a fake machine in a temporary folder.
