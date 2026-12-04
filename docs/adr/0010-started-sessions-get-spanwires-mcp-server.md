---
status: accepted
date: 2026-12-04
decision-makers: Marcel Bruckner
---

# A started session gets Spanwire's MCP server, with its agent's token, in its arguments

## Context and Problem Statement

Every session a station starts is to work on Spanwire as an agent from its first turn, without a browser sign-in (Spanwire/spanwire#205, Spanwire ADR 0051). Spanwire sends `start` an MCP address and a session token for that agent (protocol 3). The station must put them into the session's MCP configuration, and the token must not outlive the session in a file or a log. How does the station hand them to Claude Code?

## Decision Drivers

- The token lives as long as the session: nothing of the station's keeps it.
- Every wake (`claude --bg --resume`, ADR 0006) must keep the configuration, without flags.
- Only Claude Code's own mechanisms (ADR 0003).

## Considered Options

- `claude --bg … --mcp-config '<json>'` with the token in the JSON.
- A `.mcp.json` the station writes into the session's folder.
- An environment variable the configuration refers to (`${SPANWIRE_TOKEN}`).

## Decision Outcome

Chosen option: "`--mcp-config` with the token in the JSON". `start` with `mcp` runs `claude --bg --permission-mode auto -n <name> --mcp-config '{"mcpServers":{"spanwire":{"type":"http","url":<url>,"headers":{"Authorization":"Bearer <token>"}}}}' -- <first request>`. `--mcp-config` takes several values, so it comes before `--`. The address must pass the same check as the station's own (https, or http under `--allow-http` or on loopback); the token must look like one. Whatever claude says back has the token cut out before it reaches a log or Spanwire.

Checked on Claude Code 2.1.337 with a throwaway session and a local MCP server: the session called the server with the header from the start. Claude Code keeps the configuration with the session (`respawnFlags` in `~/.claude/jobs/<id>/state.json`, mode 0600), a plain `--resume` says "woke session … with its saved options (--permission-mode, -n, --mcp-config)" and uses it, and `claude rm` deletes that folder. `--resume` with `--mcp-config` starts a copy, so `wake` can't give an older session a token and stays unchanged. `${VAR}` in `--mcp-config` is not expanded, and the background session is started by Claude Code's daemon, not with the launcher's environment, so an environment variable doesn't reach it. A `.mcp.json` would be the station's own file holding the token, shared by every session in the folder and left behind unless something deletes it.

### Consequences

- Good, because the station keeps no token anywhere, and the session keeps its configuration across wakes and respawns.
- Bad, because the token is in the arguments of the `claude --bg` launcher for about a second, where other users of the server can read it in the process list. The background session itself runs without it in its arguments.
- Bad, because the station relies on Claude Code keeping `--mcp-config` with a background session; a Claude Code that stopped doing so would start sessions that lose Spanwire on their first wake.
