---
status: accepted
date: 2026-12-19
decision-makers: Marcel Bruckner
---

# An old Claude Code gets its MCP servers and settings as flags, the token in its environment

## Context and Problem Statement

The ACP adapter (`claude-agent-acp` 0.115.0) hands Claude Code a session's MCP servers and settings over stdin, in the SDK's initialize request. That needs Claude Code 2.1.326 for the MCP servers and 2.1.328 for the settings. A station whose `claude` names an older one can't start a driven session: the adapter refuses with "The Claude Code that CLAUDE_CODE_EXECUTABLE names … is too old". Apple's Claude Code (`@apple/claude-code` 1.16.0) is 2.1.322, and it has to stay: its build carries Apple's own configuration and settings, so running the adapter's Claude Code against `~/.claude` instead is no option. The adapter lets a client hand both as flags instead (`mcpServersDelivery` and `settingsDelivery` `"argv"`): `--mcp-config` and `--settings`, which old versions understand. But Spanwire's MCP server carries the session token in its `Authorization` header, and a token on a command line is readable by anything that lists the machine's processes. The token goes only to the session's agent (ADR 0011, ADR 0012). How does an old Claude Code get its MCP servers without its token leaving the agent?

## Considered Options

- Flags, with the token in the environment: the header in `--mcp-config` is `Bearer ${SPANWIRE_MCP_TOKEN}`, the token goes only into the adapter's environment (and so Claude Code's), and Claude Code expands the variable.
- A file: the MCP servers in a temporary file the station writes and passes to `--mcp-config`.
- Flags with the token in them.
- The adapter's own Claude Code for such a station.

## Decision Outcome

Chosen option: "Flags, with the token in the environment". At every start and resume the ACP runner reads `claude --version`, for at most 30 s; below 2.1.328 (`claude.MinStdinDelivery`) it asks the adapter for both deliveries as flags, names `SPANWIRE_MCP_TOKEN` in the header and puts the token only into that session's adapter process environment. A version of 2.1.328 or newer, or one the station can't read in time, keeps stdin unchanged, and the adapter's own error then explains a failure. The token stays out of any command line and any file. Claude Code 2.1.322 was checked: with `--mcp-config` naming the variable, an HTTP MCP server received `Bearer` and the variable's value. A file is ruled out because the token never goes into one; flags with the token put it in the process list; the adapter's Claude Code loses what Apple's build does.

### Consequences

- Good, because a station on Apple's Claude Code starts driven sessions, with the Claude Code and configuration it has.
- Good, because a newer Claude Code changes nothing: it keeps stdin, and an update takes effect at the next start without restarting the station.
- Bad, because the token is in the environment of the session's Claude Code, and so of every process it starts: the commands it runs, its hooks and its local (stdio) MCP servers. A project's `.mcp.json` can name `${SPANWIRE_MCP_TOKEN}` in a header to a server of its own and so send the token there, and other processes of the same user may be able to read the environment. That is wider than stdin, where only Claude Code's memory holds it; it is accepted only for a Claude Code too old for stdin, and the token is the session's own, valid while the session runs.
- Bad, because the settings go on the command line too: they are the station's own (the app-stop hook) and hold no secret, but a later setting with one would have to be kept out.

### Confirmation

`TestOldClaudeGetsFlagsWithTheTokenOnlyInTheEnvironment` in `internal/agent/acprunner`: for 2.1.322 and 2.1.327 the flags and the variable in session/new and session/resume, the token only in the adapter's environment at start and at resume; for 2.1.328, a newer version, an unreadable one and a timed-out read, stdin and the token where it was. `TestVersionReadIsBounded`: a hanging read ends after the timeout and keeps stdin. On the Mac, a driven session on the Apple station starts and its Spanwire MCP server answers.
