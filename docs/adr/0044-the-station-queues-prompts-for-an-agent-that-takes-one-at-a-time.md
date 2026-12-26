---
status: proposed
date: 2026-12-26
decision-makers: Marcel Bruckner
---

# The station queues prompts for an agent that takes one at a time

## Context and Problem Statement

A prompt sent while an OpenCode session works is refused by OpenCode and lost (#152). Several clients can write to one session at once: its page, an editor at the local door, a coordinator over MCP or REST. None of them knows what the others sent, and the station passed every prompt on as it came.

What the agents do with a second `session/prompt` during a turn:

| Agent                                    | A second prompt during a turn                                                 | A cancel                                                        |
| ---------------------------------------- | ----------------------------------------------------------------------------- | --------------------------------------------------------------- |
| OpenCode 2.6.7                           | Always refused: "Session already has an active ACP prompt" (source, and live) | Ends the turn; nothing without one                              |
| Qwen Code (source)                       | Aborts the running turn and takes its place                                   | Ends the turn                                                   |
| Claude Code, stream-json (2.1.358, live) | Taken into the running turn at its next step; one result for all              | Ends the turn; prompts it took still run                        |
| Claude Code, ACP adapter (source)        | Queued by the adapter (`promptQueueing`)                                      | Answers every prompt it has as `cancelled`; one sent later runs |

Who keeps a prompt the agent can't take yet, and what becomes of it when the session is cancelled, stopped, or loses its process or its station?

## Considered Options

- **The station queues, for the kinds of agent that don't.**
- **The hub or each client queues.** The local door's clients don't pass the hub, and two clients would still collide.
- **Send again when the agent refuses.** It needs each agent's own error, and Qwen Code doesn't refuse: it drops the running turn.
- **The station queues for every agent.** Claude Code would lose that a prompt can steer the running turn.

## Decision Outcome

Chosen: the station queues, for the kinds of agent that don't.

- **A kind of agent says whether it queues itself** (`Kind.QueuesPrompts`, ADR 0036). Only Claude Code does. A kind that says nothing gets one prompt at a time, which is safe with every agent.
- **In order, one per ended turn**, whoever sent them. Every prompt takes this one way, also when nothing waits.
- **A prompt shows in the conversation when it was sent.** Its echo goes out once the station has it, not when its turn comes. The session stays `working` while prompts wait.
- **A cancel ends the turn and drops the waiting prompts**, each answered with `stopReason: "cancelled"`. The Claude adapter does the same, and Spanwire's clients end a prompt by its own id. A prompt sent after the cancel runs. Stopping or closing the session drops them the same way.
- **Waiting prompts are kept on disk**, images included, under `waiting/` in the station's data folder, readable by its user only, and deleted when answered. ADR 0040 kept images only in the agent's transcript; one that waits is now kept here as well, until its turn is over. Prompts survive a restart of the station; one the agent was working on counts as open when its process still runs.
- **When the process ends by itself while others wait**, the session is resumed. The prompt that was cut off goes first, once more, under its own id, then the others. A prompt that ends the process twice is answered with an error, so a crash can't loop. If the session can't be resumed, every sender gets the reason as an error. With nothing waiting, everything stays as it was.
- **A prompt the agent still refuses** goes to its sender as an error. The session goes back to the state it had, and the next prompt goes.
- **At most 50 prompts and 32 MiB wait for a session.** One beyond is refused before it shows in the conversation.
- **The local door's request ids are unique over restarts**, because an answer can now come after one.

### Consequences

- Good, because no prompt is lost, and no client needs to know which agent it writes to.
- Good, because a new agent works without anything being known about its queue.
- Bad, because a prompt can't steer a running OpenCode or Qwen Code turn: it waits, or the person cancels first. OpenCode's own `steer` extension could change that later.
- Bad, because a prompt cut off with its process runs again, and what it did the first time may be done twice.
- Bad, because a station killed between noting a prompt as given and writing it to the agent leaves a session that shows `working` until it is cancelled or stopped.
- Bad, because Spanwire still marks a session as "needs you" for any prompt answered with an error (Spanwire ADR 0100). The station can't tell it that the session goes on; that needs a change there.

### Confirmation

`internal/driver/waiting_test.go` runs the driver against a fake agent that refuses a second prompt: order, two clients, an image, cancel, stop, a refusal, the end of the process, and a restart. `TestLiveOpenCodeWaiting` (`-tags live`) does it with the real OpenCode, and fails once OpenCode no longer refuses.
