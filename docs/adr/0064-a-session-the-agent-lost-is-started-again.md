---
status: proposed
date: 2026-12-30
decision-makers: Marcel Bruckner
---

# A session the agent lost is started again, and its prompt sent once more

## Context and Problem Statement

The station notices that a session ended when the ACP adapter's process ends. When only the Claude Code under the adapter goes (seen with a killed container, Spanwire/spanwire#536), the adapter lives on and answers every prompt with `-32002 Resource not found` until someone reloads the session (#231).

## Considered Options

- Resume on the same adapter with `session/resume`: it works, but not for a session the station picked up after its own restart, whose runner holds no parameters.
- Restart the process and resume, as a reload does (chosen).
- Show the error and leave the reload to the person.

## Decision Outcome

For Claude Code, the driver holds back a `-32002` answer to an open prompt, ends the adapter, resumes the session and sends the open prompts again under their ids. A prompt is sent again once: a second `-32002` reaches its sender.

### Consequences

- Good, because the person sees the answer and not an error, with no reload.
- Bad, because a turn that had already run tools before the loss may run them again.
- Bad, because prompts sent before a station restart can't be sent again and are answered with an error.
