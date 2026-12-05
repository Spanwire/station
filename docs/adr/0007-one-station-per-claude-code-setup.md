---
status: accepted
date: 2026-12-04
decision-makers: Marcel Bruckner
---

# One station per Claude Code setup, by name

> Amended by [ADR 0013](0013-one-agent-interface-acp-first-stream-json-fallback-and-a-supervisor.md): each named station also has its own supervisor service, `spanwire-station-sessions-<name>`, and its own data folder.

## Context and Problem Statement

Some people run several Claude Code setups as one user on one machine, each through its own command with its own configuration folder: for example a wrapper script `work-claude` that runs Claude Code with `CLAUDE_CONFIG_DIR=~/.claude-work`, next to the plain `claude` with `~/.claude`. Each setup has its own account, settings and sessions, and each should be a station of its own in Spanwire (Spanwire/station#5).

Until now a station always ran `claude` from PATH, read sessions and transcripts from `~/.claude`, saved one configuration file and installed one service, `spanwire-station`. A second `station install` replaced the first. How does one machine carry several stations?

## Decision Drivers

- An existing install keeps working unchanged after an upgrade: same configuration file, same service, same behaviour.
- Each station is complete on its own: its own token, command, configuration folder, configuration file and service. Nothing is shared that two stations could fight over.
- Only Claude Code's own mechanism to choose a configuration folder, `CLAUDE_CONFIG_DIR`.

## Considered Options

- Named instances: `--name` picks the configuration file and the service; `--claude` and `--claude-config-dir` say which setup the instance serves.
- One station serving every setup, with a list of commands and folders in one configuration file.
- Reading the configuration folder out of the wrapper script.

## Decision Outcome

Chosen option: "named instances", because each setup is then a separate station in Spanwire with its own token, as it is in reality, and a station's code stays about one setup.

- `--name <name>` (lowercase letters, digits and dashes, at most 32, not `config`) on `install`, `uninstall`, `status`, `run` and `snapshot`. A named instance's configuration file is `<name>.json` next to the default `config.json` (`~/.config/spanwire-station/`, or `/etc/spanwire-station/` for root), and its service is `spanwire-station-<name>`, as the systemd unit and as the launchd label alike, following the default's `spanwire-station`. Its service runs `station run --name <name> --config <file>`. Without `--name` the file, the service and its arguments are what they were.
- `--claude <command>`: a name on PATH or a path, resolved to an absolute path at install, and refused unless it is an executable file. A shell alias or function can't be run by a service; the error says to write it as a script. Without it, `claude` from PATH, as before.
- `--claude-config-dir <folder>`: Claude Code's configuration folder, `~/.claude` by default, stored in the configuration file as `claudeConfigDir`. The station reads `sessions/` and `projects/` there, watches them, and checks the trust prompt in `<folder>/.claude.json` (`~/.claude.json` for the default folder). For any folder but the default, every `claude` the station runs gets `CLAUDE_CONFIG_DIR=<folder>`. A wrapper that sets `CLAUDE_CONFIG_DIR` itself overrides that, so both agree as long as the flag names the wrapper's folder.

The station keeps no other state on disk: no lock, pid or cache file. So two instances share nothing but the binary.

The wrapper is not read: it is a program, and guessing its folder from its text would be fragile. The person installing names the folder once.

### Consequences

- Good, because existing installs and Spanwire's existing install command keep working without change.
- Good, because each setup shows up, starts and wakes sessions with its own account and settings.
- Bad, because nothing stops two instances from naming the same configuration folder; both then report the same sessions. Install the instances with different folders.
- Bad, because `station uninstall` without `--name` removes only the default instance; each named one is removed by its name.
