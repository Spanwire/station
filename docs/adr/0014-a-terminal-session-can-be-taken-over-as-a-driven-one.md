---
status: accepted
date: 2026-12-10
decision-makers: Marcel Bruckner
---

# A terminal session can be taken over as a driven one

## Context and Problem Statement

Spanwire can chat with a driven session (ADR 0012), but most sessions on a server today were started by hand: `claude` in a terminal, often in tmux, or `claude --bg`. The station only watches those; a person can message them through a wake, but can't see their conversation or answer their requests on Spanwire. People who want to work in Spanwire only should be able to move such a session over without losing its conversation (Spanwire#253, "Continue in Spanwire"). ADR 0003 says the station never drives a terminal or tmux to run Claude. How does a terminal session become a driven one?

## Decision Drivers

- The conversation goes on: the same session id, its history on the session page from the start.
- Nothing typed into a terminal: ADR 0003 holds.
- Never two processes writing the same conversation.
- No take-over in the middle of a turn, and a refusal leaves the terminal session as it was.

## Considered Options

- `take_over`: the station ends the terminal session's `claude` and resumes its conversation as a driven session.
- Mirror the terminal: read its transcript and type the person's messages into the tmux pane.
- Leave terminal sessions as they are; only new sessions are driven.

## Decision Outcome

Chosen option: "`take_over`" (wire protocol 5). The station takes over only a session `claude agents` lists, that is not busy, whose folder lies under one of its roots and with a mode its settings allow; it checks all of that before it ends anything. Then it ends the session's `claude`: `claude stop <short id>` for a background session, SIGTERM (SIGKILL after 10 seconds) to the listed process of one in a terminal. It resumes the conversation with ACP `session/resume` under the runner new sessions start with, registers it as a driven session with the terminal session's name and folder, and reports it as driven from then on; the snapshot already leaves out a `claude agents` entry the driver has. The history comes from the transcript, as for every driven session. The tmux pane keeps its shell; the person closes it or uses it for something else.

The action takes a session id and nothing else of the terminal session: no command and no path, so it fits the station's fixed actions.

### Consequences

- Good, because a person moves a session to Spanwire in one click and keeps its conversation.
- Good, because ADR 0003 holds: the station ends a process, it never types into a terminal.
- Bad, because whoever was looking at the terminal sees their `claude` end. Spanwire asks the person before it sends `take_over`.
- Bad, because a session whose folder lies outside the station's roots can't be taken over until the owner adds a root.

### Confirmation

`internal/actions/takeover_test.go`: a terminal session is ended with SIGTERM and resumed with `session/resume`; a background one is stopped with `claude stop`; a busy, unknown or outside-the-roots session is refused with nothing ended. `internal/wire/protocol5_test.go` pins the fixtures.

## Pros and Cons of the Options

### Mirror the terminal

- Good, because the person can still type in the terminal too.
- Bad, because it drives tmux, which ADR 0003 rules out, and can't show permission requests or answer them.

### Leave terminal sessions as they are

- Good, because nothing is ended.
- Bad, because a person who wants to work on Spanwire only has to finish every running session first.
