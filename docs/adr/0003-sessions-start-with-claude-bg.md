---
status: accepted
date: 2026-12-02
decision-makers: Marcel Bruckner
---

# Sessions start with `claude --bg`, not inside tmux

> Amended by [ADR 0012](0012-stations-relay-acp-for-driven-sessions.md) and [ADR 0013](0013-one-agent-interface-acp-first-stream-json-fallback-and-a-supervisor.md): sessions Spanwire drives are started by the station itself, through the ACP adapter or stream-json; `claude --bg` stays for every other session.

## Context and Problem Statement

A station starts Claude Code sessions for Spanwire and reports what each one is doing. Claude Code can run inside a terminal multiplexer such as tmux, which the station would then have to drive, or as a background session that Claude Code itself manages. Claude Code already starts, lists, stops, removes and restarts its sessions on the machine it runs on. What it lacks is a way to reach them from a phone or a chat. How does a station start, list and stop sessions?

## Decision Drivers

- Every started session must be reachable from claude.ai (Remote Control) without a terminal.
- The station must not type into terminals or parse what a screen shows.
- Few moving parts on the server: Claude Code, git, gh.

## Considered Options

- `claude --bg`: Claude Code's own background sessions.
- A tmux session per Claude session, started and read by the station.

## Decision Outcome

Chosen option: "`claude --bg`". Claude Code already is the management plane on each machine. The station is a thin layer that makes it reachable through Spanwire: it wraps Claude Code's own commands and adds only what they lack, which is what state a session is in (working, needs you, unsaved work, PR open, done) and the clean-up of leftover tmux sessions. Checked on Claude Code 2.1.334:

- **Start:** `claude --bg --permission-mode auto -n <name> "<first request>"`, with the first request optional. It prints `backgrounded · <short id> · <name>`, and Remote Control is active from the start. The station always passes this as an argument vector, never through a shell, so a first request can hold quotes, `$(…)` and newlines.
- **Trusted start folder:** the session's folder must be one Claude Code already trusts. Otherwise it fails with "Workspace not trusted. Run `claude` in <dir> once and accept the trust prompt, then retry." Each station has one start folder (`--start-dir`), and installing a station means running `claude` there once.
- **List:** `claude agents --json` (`--all` for finished ones) lists every session, whether it was started in a terminal or in the background. For each it gives the pid, id (background sessions only), folder, kind (`interactive` or `background`), start time in milliseconds, session id, name and status (`busy` or `idle`).
- **Details:** `~/.claude/sessions/<pid>.json` holds the status, when it last changed, `bridgeSessionId` (the claude.ai link is `https://claude.ai/code/<bridgeSessionId>`), and whether it runs in tmux.
- **Transcript:** `~/.claude/projects/<folder with / as ->/<session id>.jsonl`, from which the station reads the first request and what the session last did.
- **Stop:** `claude stop <id>` stops a session and keeps its conversation, so it can be resumed. `claude rm <id>` removes a finished session.
- **Look and take over:** `claude logs <id>` prints a session's recent output, `claude attach <id>` opens it in a terminal, and `claude respawn --all` restarts sessions on a new Claude Code version. The station doesn't need these to work, but they are why it needs no log viewer or terminal of its own.
- **Remote Control** is on for every session when `remoteControlAtStartup` is `true` in the user's Claude settings.

tmux comes in only for the sessions the station did not start: it lists interactive sessions people opened themselves in tmux, and closes tmux sessions that no longer have Claude in them (`kill_tmux`, on request only).

### Consequences

- Good, because starting, listing and stopping are each one Claude Code command, and the station adds no session bookkeeping of its own.
- Good, because every session started through Spanwire is open on claude.ai from the start.
- Good, because the station works wherever `claude --bg` works. Native Windows needs to be checked; only the tmux clean-up would be missing there.
- Bad, because the station depends on the output of `claude agents --json` and on files under `~/.claude/`, which Claude Code may change without notice. The station reads them in one package (`internal/claude`) with tests against recorded output, and reports a session as `unknown` rather than failing when a field is missing.
- Bad, because a start folder that was never trusted fails on the first start. The installer says so, and the station reports Claude Code's message to Spanwire as it is.
