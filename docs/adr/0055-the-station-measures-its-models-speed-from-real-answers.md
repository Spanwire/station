---
status: proposed
date: 2026-12-27
decision-makers: Marcel Bruckner
---

# The station measures its model's speed from real answers

## Context and Problem Statement

Nobody could say how fast a machine's model is without a benchmark. How fast does it write?

## Considered Options

- From the sessions' own answers (chosen).
- A request of the station's own from time to time: it takes room on the server from the work, and a short one says little.
- The model server's own statistics: every server has others, or none.

## Decision Outcome

The station measures a turn from the session/update notifications of the turn it gave the agent, and takes the tokens from the answer to the prompt: outputTokens and thoughtTokens together. A stretch of writing runs from the first piece of text or tool input to the last, and a tool's input ends a stretch when the tool starts; the time a tool runs, or a person is asked, between stretches does not count. A turn that wrote for less than 2 seconds or with fewer than 50 tokens is left out, and the speed is the tokens of the last 5 turns over the seconds they wrote. Only agents that take one prompt at a time are measured, and only turns the station gave the prompt for; a session taken over after a restart has no turn being measured. The speed goes in the offer of an agent that runs the station's own model, rounded to one digit.

### Consequences

- Good, because it costs no request and shows what sessions really get.
- Bad, because several sessions at once share the server, so the number falls while the machine is busy.
- Bad, because an agent that doesn't say its tokens over ACP gets no number.
- Neutral, because nothing is decided by it yet.

### Confirmation

`TestTextOnly`, `TestToolInputCountsAndToolRunDoesNot`, `TestProgressOfARunningToolDoesNotCount`, `TestATurnThatIsTooShortIsLeftOut`, `TestATurnWithTooFewTokensIsLeftOut`, `TestTheSixthTurnPushesTheFirstOut` and `TestAnEmptyMeterSaysFalse` in `internal/speed`, and `TestSpeedFromARealAnswer` and `TestNoSpeedWithoutUsage` in `internal/driver`.
