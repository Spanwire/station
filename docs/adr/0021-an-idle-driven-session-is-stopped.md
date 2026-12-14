---
status: accepted
date: 2026-12-14
decision-makers: Marcel Bruckner
---

# An idle driven session is stopped

## Context and Problem Statement

A driven session's process runs until someone stops it, so idle sessions pile up (#64). On the coordinator on 2026-12-14, 13 driven sessions were running. Each was a Claude Code process plus its ACP adapter, about 330 MB per session and 4.3 GB together, on a machine with 8 GB. Seven of them were 20 to 44 hours old, and nobody had written to them for hours. A process's memory doesn't grow with its age, so this isn't a leak: these are processes nobody ends. `doneAfterMinutes` only marks a session Done on the page and never ends its process. When should the station end a driven session's process on its own, without losing the session?

## Considered Options

- Stop a driven session after it has been idle for a set time, as Stop does. The time is a station setting.
- Leave it to people: they stop sessions by hand, or remove them in bulk.
- Limit the number of running driven sessions per station, and stop the least recently used when a new one starts.

## Decision Outcome

Chosen option: "Stop after a set idle time". A stopped driven session keeps its conversation, and a prompt from Spanwire already resumes it (`sendStopped`). Stopping frees the memory and loses nothing.

- Idle means that for `stopIdleAfterMinutes` minutes, no turn is running, no request is waiting on a person, and no new message has come in. The request can be the station's own, or one from Remote Control or the terminal. A message counts whether the station relayed it or it was only written to the transcript. The station uses the same busy check as Reload (`len(prompts)`, `len(requests)`, `RunningAs(…).Busy`). It also checks when the transcript last changed, so a session doing its own work isn't stopped: a background job, a long tool call, a turn from the Claude app.
- The station checks once a minute (`Driver.StopIdle`). It stops the session as Stop does: the process ends, the session shows as Stopped with `stoppedReason` `idle`, and the log says `driven session stopped session=<id> reason=idle`.
- `stopIdleAfterMinutes` is a station setting, not a per-person choice. Spanwire sets it in the station's settings (the `settings` action, wire protocol 9), next to the default mode and slash commands, which only the station's admin may change. The default is 60 minutes, 0 turns it off, and the most is a week (10080). The station's configuration file holds the same value for a station without Spanwire. It isn't a limit like `allowBypass`: the configuration's value applies until Spanwire sets one, and Spanwire's value then holds, also across restarts (`settings.json`). Settings saved before this change have no value, so the configuration's value applies to them.
- `doneAfterMinutes` stays as it is: it only marks a session Done on the page.

### Consequences

- Good, because idle sessions no longer hold memory for hours or days, and nothing is lost: the next prompt from Spanwire resumes the conversation.
- Good, because it uses the busy check Reload already relies on, so it can't stop a turn that is running.
- Bad, because while a session is stopped, its Remote Control conversation in the Claude app is gone. A message typed there reaches nothing until the session is resumed from Spanwire. This is accepted: the work happens in Spanwire, not in the Claude app.
- Bad, because the first prompt after a stop waits for the session to resume, which takes a few seconds.

### Confirmation

Unit tests with a fake clock in `internal/driver/idle_test.go`: a session is stopped after the limit and resumes with the next prompt; the time counts from the last message; a session isn't stopped while Claude Code says it is busy, within the limit of a transcript change, while a request waits, or with 0; and the setting is checked, kept across a restart and falls back to the configuration's value. Configuration: `internal/config/config_test.go`. Wire: Spanwire's fixtures, protocol 9 (https://github.com/Spanwire/spanwire/pull/340).
