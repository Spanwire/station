---
status: accepted
date: 2026-12-02
decision-makers: Marcel Bruckner
---

# Waking a session resumes it with the message

## Context and Problem Statement

Spanwire must be able to make a Claude Code session act on a message that waits for it (Spanwire/spanwire#6). A plain MCP server can't start a turn in an idle session. Claude Code's channels can, but they are a research preview, need a local program per agent, and don't appear in `claude --help`. How does a station wake a session?

## Decision Drivers

- No extra program or token per agent: the station already holds the connection to Spanwire.
- Only Claude Code's own commands, as for everything else the station does (ADR 0003).
- The session keeps its conversation and its claude.ai link.

## Considered Options

- A `wake` action that resumes the session with `claude --bg --resume` and the message as its next turn.
- A channel server that Claude Code starts in each session and the station feeds.

## Decision Outcome

Chosen option: "resume with the message". The station gets one more fixed action, `wake`, which takes a session and the message text. The message is passed as one argument and is never run.

Checked on Claude Code 2.1.334 with a throwaway session:

- **Stopped or finished:** `claude --bg --resume <session id> "<message>"` continues the same session under the same id and the same claude.ai link (`bridgeSessionId`), and answers the message as its next turn in the same transcript.
- **Flags start a copy:** with flags such as `--permission-mode`, the same command starts a copy instead and says so. Without flags, the session continues with its saved options. `wake` never passes flags.
- **Still running and idle:** `--resume` starts a copy and says so. `wake` first runs `claude stop <id>`, which keeps the conversation, then resumes. `claude agents` drops the session about a second before its process exits, and resuming in that second also starts a copy. So `wake` waits for the process to exit, and retries once if a copy started anyway.
- **Busy:** `wake` doesn't interrupt. The message waits until the session is idle, and Spanwire sends `wake` then.

### Consequences

- Good, because waking needs nothing on the server beyond the station and Claude Code.
- Good, because the woken session is the same conversation, with the same link on claude.ai.
- Bad, because a running session is stopped and started again to be woken. That takes a few seconds and restarts its MCP servers and hooks.
- Bad, because the station relies on Claude Code's resume behaviour, including the copy rule above. The station checks for the "started a copy" notice, removes any copy, and reports a failed wake to Spanwire instead of leaving a second session behind.
- Channels can replace the stop-and-resume step once they are stable, without changing what Spanwire sends.
