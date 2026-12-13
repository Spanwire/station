---
status: accepted
date: 2026-12-13
decision-makers: Marcel Bruckner
---

# Remote Control needs a minimum Claude Code

## Context and Problem Statement

A `/clear` splits a driven session: the station stops the process and resumes the new session in a new one (ADR 0015). ADR 0015 doesn't cover Remote Control. Whether the Claude app's conversation survives the split is up to Claude Code. The new process resumes the Remote Control link it finds in the new session's transcript. Claude Code 2.1.337 records the old link's shutdown in the cleared session's transcript, so the new session keeps the link and the app stays connected. Claude Code 2.1.322 records it in the new session's transcript, so the resumed process opens a new link. The app's conversation then stays "Remote Control disconnected", and messages typed there go nowhere (#54). The station can't tell which version it is driving. How does it keep a `/clear` from cutting the app off?

## Considered Options

- Minimum version: before starting a driven session with Remote Control, the station reads `claude --version` and refuses the session when it is older than the oldest version known to keep the link.
- Check after the split: after the resume, compare the Remote Control link in the cleared and the new transcript, and log or report a change.
- Both.

## Decision Outcome

Chosen option: "Minimum version". It catches the problem before a session depends on it, and it relies only on `claude --version`, not on Claude Code's internal transcript format. The minimum is 2.1.337 (`claude.MinRemoteControl`), the oldest version seen keeping the link; versions between 2.1.322 and 2.1.337 weren't tried. A start or a take-over with Remote Control on an older Claude Code is refused with a message that names both versions. A start without Remote Control isn't checked. A version the station can't read lets the session start, with a warning in the log.

### Consequences

- Good, because the refusal says what to do (update Claude Code, or start without Remote Control) before any conversation is lost.
- Good, because the station reads the version at every such start, so an update takes effect without restarting the station.
- Bad, because sessions already running, and resumes of them (Reload, a split), aren't checked: they started before the check, or with a Claude Code that passed it.
- Bad, because the minimum is a version seen working, not the version that fixed it, and it has to be raised by hand if a later Claude Code changes the behaviour again.

### Confirmation

Unit tests in `internal/claude/version_test.go` and `internal/driver/remotecontrol_test.go`. On the Mac, a `/clear` from the Claude app in a session started with Claude Code 2.1.337 kept the app's conversation connected (#54).
