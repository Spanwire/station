---
status: proposed
date: 2026-12-27
decision-makers: Marcel Bruckner
---

# Real work replaces the one-token request

## Context and Problem Statement

The station asks a busy model server for one token every minute, only to learn how long it takes, and takes room from the work. While the sessions of an agent get their first words quickly from the model server, the station no longer sends its one-token request to that server; the time the real work waited is the measurement. How does the station know how long the server takes without asking it itself?

## Considered Options

- Take the time from the sessions' own first pieces and ask only when that says too little (chosen).
- Go on asking every minute.
- Never ask: then a full server and a long prompt look the same.

## Decision Outcome

This narrows ADR 0038: the wait of a busy agent may now come from real work. ADR 0053 stays as it is. The model is asked when the station gives a turn the prompt, and again once every tool begun has ended; the first piece after an ask ends the wait, and the waits of the last 2 minutes are kept per agent. While a session of the agent works, the newest wait shorter than 3 seconds within the last 2 minutes is the measurement and no request is sent; a quick one counts even beside slow ones, because a slow one can also come from a long prompt, and the newest, because the room for another task is judged only by a wait measured after the last session started. A longer wait or none still asks for one token, and an idle agent is asked for `/models` as before.

### Consequences

- Good, because a server that works well gets no extra request.
- Good, because the number is what sessions really wait.
- Bad, because a quick first piece says only that one session was served, not that there is room for one more.
- Bad, because an agent that writes two tools' inputs one after the other may look asked again in between, which gives a wait that is too short.

### Confirmation

`TestTheFirstPieceAfterAskedEndsTheWait`, `TestALaterAskedReplacesTheEarlierOne`, `TestAPieceWithoutAskedIsNoWait`, `TestToolBegunEndsTheWaitLikeWrote`, `TestToolEndedAsksAgainWhenNoOtherToolIsOpen`, `TestToolEndedWhileAnotherToolIsOpenAsksNothing`, `TestToolEndedForAnIdNeverBegunDoesNothing`, `TestToolEndedWithoutToolCalledCountsAsEnded`, `TestWaitsQuickIsTheNewestQuickNotTheShortest`, `TestWaitsQuickNewerSlowDoesNotHideOlderQuick`, `TestWaitsQuickExactlyUnderIsNotQuick`, `TestWaitsQuickSaysFalseWhenNoneAtOrAfterSince`, `TestWaitsQuickEmptySaysFalse` and `TestWaitsAddDropsWhatIsOlderThanTwoMinutes` in `internal/speed`, `TestRealWaitFromARealTurn` and `TestRealWaitWithoutATurn` in `internal/driver`, and `TestWaitBusyQuickRealWaitSendsNoRequest`, `TestWaitBusySlowRealWaitSendsOneToken`, `TestWaitBusyNoRealWaitSendsOneToken` and `TestWaitIdleQuickRealWaitAsksModels` in `internal/load`.
