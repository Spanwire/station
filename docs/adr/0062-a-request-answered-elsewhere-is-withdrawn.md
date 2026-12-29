---
status: proposed
date: 2026-12-29
decision-makers: Marcel Bruckner
---

# A request answered elsewhere is withdrawn

## Context and Problem Statement

A driven session asks Spanwire for a permission or a question (`session/request_permission`, `elicitation/create`). The station tracks the ask as open, pins the process line it came in on, lists it in the snapshot, and posts it again after a restart, since the open requests live in memory only (#130). But the person can answer the ask outside Spanwire — in Claude Code's own terminal or in the Claude app — and Claude Code then goes on by itself: the tool's result comes back on the stream, or the stream says `control_cancel_request`. The station takes no notice: the snapshot goes on listing an ask that is answered, and a restart posts it again (Spanwire/spanwire#646). How does the station learn that an ask was answered elsewhere, and withdraw it — so the snapshot stops listing it, a later answer from Spanwire is refused as answered already, and a restart does not post it again?

## Considered Options

- Let the stream-json translator send an internal signal the driver acts on before relaying (chosen): the translator is the one part that reads Claude Code's stream and knows which ask is pending; the signal names the agent's own request id, and the `_` prefix is the station's mark for a method that is never relayed — the filter refuses `_` methods in both directions — so nothing of it reaches the hub's wire (ADR 0027).
- Let the driver withdraw an ask when the tool call's update says it ended: the driver's handling of a session's updates is the one every agent kind's runner feeds — Claude Code's ACP adapter, Qwen Code and OpenCode among them — so the withdrawal would apply to every agent kind, including ones that never send these signals. The change would reach beyond the sessions that need it.

## Decision Outcome

The stream-json translator sends an internal notification — `_station/withdrawn`, naming the agent's own request id and the reason — when Claude Code has answered an ask on its own: the tool result of the ask's tool use comes back on the stream (reason "tool result"), or the stream says `control_cancel_request` for the ask (reason "control_cancel_request"). The driver takes the signal before the filter and the relay, so it never reaches the hub's wire (ADR 0027), the session's ring or its record. The driver drops the ask from the session's open requests, re-derives the status, and releases the line the ask pinned; the snapshot stops listing it, and an answer from Spanwire afterwards is refused as answered already, as an answer to a request that is not open is refused anywhere.

An ask Spanwire answered itself behaves exactly as before: the translator drops the ask from pending when it passes the answer on, so the tool result that follows finds nothing pending and sends no signal.

A withdrawn ask is not posted again after a restart: the ask's line is released when the withdrawal is handled, and the note of the lines moves past it — the signal is the result line's last item, and the note follows it — so the replay after a take-over, pinned lines up to the noted line first and the lines after next, skips the released ask's line, re-tracks nothing, and AskAgain, which posts the open requests the driver keeps in memory, finds none. A signal for a request the driver does not track — withdrawn already, or a fresh translator after a restart — is a no-op.

### Consequences

- Good, because the snapshot lists only the asks that are open, and an answer from Spanwire for an ask answered elsewhere is refused instead of passed on to an agent that has moved past it.
- Good, because a restart does not post a withdrawn ask again: its line is released when it is withdrawn, and the note of the result's line passes it by.
- Good, because only the stream-json sessions change: the translator that reads Claude Code's stream is the only sender, the signal is internal to the station, and the other agent kinds' runners are untouched.
- Bad, because the ask's message stays in the session's ring and its record until it ages out, as every posted message does: a replay from before the ask can still hand it on, though the snapshot no longer lists it.
- Bad, because a station that crashes before it notes the result's line replays the ask's line once more and posts it again; the replayed result withdraws it again, so it does not stay, but Spanwire sees the ask once more.

### Confirmation

`TestPermissionResultWithdrawsAsk`, `TestQuestionResultWithdrawsAsk`, `TestCancelRequestWithdrawsAsk`, `TestCancelRequestWithdrawsWithFreshTranslator`, `TestSelfAnsweredAskNotWithdrawn` and `TestOrdinaryToolResultNoSignal` in `internal/agent/streamjson`: the signal names the ask's id and the reason, a fresh translator still signals a cancel, an ask Spanwire answered itself sends none, and an ordinary tool result sends none. `TestPermissionAnsweredElsewhereIsWithdrawn`, `TestQuestionAnsweredElsewhereIsWithdrawn`, `TestCancelRequestWithdrawsAsk` and `TestWithdrawnRequestNotPostedAfterRestart` in `internal/driver`: the snapshot stops listing the ask, the session goes idle, a later answer is refused, and a restart posts nothing again. The recorded fixtures `testdata/streamjson/permission.acp.json` and `question.acp.json` carry the signal.
