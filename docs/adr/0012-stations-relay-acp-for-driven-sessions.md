---
status: accepted
date: 2026-12-05
decision-makers: Marcel Bruckner
---

# A station relays the Agent Client Protocol of the sessions it drives

## Context and Problem Statement

Spanwire is to be where people work with their Claude Code sessions: watch a turn as it happens, send a prompt mid-turn, cancel, switch the permission mode, and answer a permission prompt or a question (Spanwire/spanwire#222, roadmap step 1). A background session started with `claude --bg` (ADR 0003) offers none of that from outside: the station can only start, wake and stop it, and read its transcript. The Agent Client Protocol (ACP) is the open JSON-RPC protocol editors use for exactly this, and Claude Code speaks it through the adapter `@agentclientprotocol/claude-agent-acp`. Spanwire decided to be the ACP client (Spanwire ADR 0055). What does the station do with a session Spanwire drives?

## Decision Drivers

- A person in Spanwire sees and directs the session as in an editor: live updates, prompts, cancel, modes, permissions, questions.
- The station stays a fixed set of actions (CLAUDE.md): no action takes a program or a path, and what reaches an agent is checked by the station, not trusted because Spanwire sent it.
- Nothing of a session's content is stored in Spanwire, and no session token on disk or in a log (ADR 0011).
- A station or Spanwire that restarts mid-turn loses no update and doubles none.

## Considered Options

- The station relays ACP between the agent and Spanwire, through a filter.
- The station translates to a protocol of its own (one action per operation: prompt, cancel, answer, …).
- Spanwire connects to the agent itself (an ACP connection per session through a tunnel).

## Decision Outcome

Chosen option: "the station relays ACP, through a filter", because ACP already describes every operation and update the page needs, an own protocol would have to grow with every ACP feature, and a tunnel would give Spanwire a connection into the machine that the station's outbound-only design (ADR 0001) avoids.

- **Driven sessions.** `start` with `driven: true` (protocol 4) starts a session the station runs itself, in an optional `folder` that must lie in or below one of the station's `roots` after cleaning the path and resolving symlinks (default: the start folder). The permission mode is chosen at start (default `auto`) and can change while it runs; `bypassPermissions` only when the station was installed with `--allow-bypass`. The station keeps a registry of its driven sessions in its data folder (`sessions.json`, mode 0600, no token, no content).
- **Three actions** carry ACP: `acp` (one JSON-RPC message from Spanwire to the session), `history` (a page of the session's past, read backwards from its transcript; the cursor is a byte offset, texts over 20 000 characters cut and marked `truncated`) and `replay` (post again what the session said after a seq). Upward, the station posts `POST /station/v1/acp` batches: every 250 ms or at 64 KB, at most 500 messages, a dense `seq` per session from 1. It keeps the last 1 000 messages of each session for `replay`, which posts them in batches of at most 4 MB; when it no longer holds the message after the seq asked (older than that, refused by Spanwire, or the session stopped), it answers `{"oldestSeq": n}`, the first seq it still holds, so Spanwire goes on from there and reads the gap from the history. A session's messages wait until a snapshot that lists it reached Spanwire, which drops what it hears of a session it doesn't know yet. The newest history page carries `seq`, the last seq Spanwire took before the transcript was read, for the page's live stream to go on from.
- **The filter** decides what passes. From Spanwire to the agent: `session/prompt` (text blocks only, at most 20 000 characters, refused, never cut; a block that starts with `/` runs one of the agent's own commands, see slash commands below; the station sets Remote Control itself, not through the filter), `session/cancel`, `session/set_mode` (a mode the agent offered; bypass only when allowed: without `--allow-bypass` the station also tells the adapter on `session/new` and `session/resume` to leave bypass out (`_meta.claudeCode.options.allowDangerouslySkipPermissions: false`), refuses the answers that leave plan mode for bypass (`exit-plan-bypass`, `exit-plan-clear-bypass`), and cancels and stops a session that reports the mode anyway), `session/set_config_option` for `model` and `effort`, and answers to the permission requests and questions the agent asked and the station saw (an answer must pick an offered option; a question's answer holds plain values). The station does `initialize`, `authenticate`, `session/new`, `load`, `resume`, `close` and `delete` itself and never relays them. Everything else is refused, `fs/*`, `terminal/*` and every `_…` extension included, with an error that starts `refused: `. From the agent to Spanwire: `session/update`, `session/request_permission`, `elicitation/create`, `elicitation/complete`, and the answers to Spanwire's requests; a request for a capability the station did not declare is answered "not offered" by the station. The station declares form elicitation and subagents, never `fs` or `terminal`. Its own requests carry ids `st-…` and their answers never leave the station. The agent numbers its requests afresh in every process, so the station relays them with the id `"<generation>:<id>"`, the generation counting the session's processes (kept in the registry, one more per resume), and gives the agent back its own id with the answer: a request after a resume never has the id of one answered before.
- **Slash commands** pass by default: Spanwire can run the agent's own commands, `/plugin` and `/marketplace` among them, which install plugins whose hooks and MCP servers run programs with no permission asked. Who may send them is whoever may direct the station (its owner, or the organization's admins); running them is that person's responsibility (Marcel's decision). The station's owner can turn them off with `station install --no-slash-commands` (`allowSlashCommands: false` in the configuration); then a prompt block that starts with `/`, leading white space and invisible format characters (Unicode Cf) aside, is refused, and a start's first prompt is held to the same rule. The snapshot's station part reports `allowSlashCommands` next to `allowBypass`, so Spanwire can say why a prompt was refused.
- **The person's words.** The agent does not echo a prompt it receives over ACP, so the station adds a `user_message_chunk` for every prompt it passes on.
- **Status for the snapshot**: `working` from a prompt until its answer, `waiting` while a permission request or question is open (listed with its title), `idle` otherwise, `stopped` without a process, with the reason. Usage, mode, model and running subagents come from the session's updates.
- **Resume.** A prompt to a stopped driven session resumes it first, with a fresh session token from `POST /station/v1/session-token` (Spanwire revokes the old one), and sends again the prompt whose turn the process's end cut off (prototype finding 3: a running turn is lost on resume). Cleanup stops a driven session that is done and never removes it; `remove` forgets it and leaves its transcript.

### Consequences

- Good, because Spanwire works with a driven session as an editor does, and every new ACP update reaches the page without a station release.
- Good, because the filter is the one place that decides what reaches an agent; it is small and tested message by message against Spanwire's fixtures.
- Bad, because the station now holds state of its own (the registry, the last messages, the open requests), where it read everything from Claude Code's files before.
- Bad, because messages over 1 MB are cut before they are posted (Spanwire's limit), and the last 1 000 messages are kept in memory only: after a station restart, a gap is read from the transcript, which shows less than the live updates.
- Neutral: sessions started with `claude --bg` (ADR 0003) work exactly as before; a station of protocol 3 or older never gets a driven start.
