---
status: accepted
date: 2026-12-14
decision-makers: Marcel Bruckner
---

# A stop typed in the Claude app stops a driven session

## Context and Problem Statement

`/exit`, `/quit` and `/stop` sent alone from Spanwire end a driven session as Stop does (#56): the station reads every Spanwire prompt and catches them before they reach the agent. Typed in the Claude app over Remote Control, they do nothing (#63). The Claude app talks to Claude Code directly through Anthropic's relay, so the station never sees the prompt. Claude Code doesn't run the commands either:

- `/stop` exists only for Claude Code's own background sessions and is off in the SDK build the adapter runs.
- `/exit` and `/quit` are terminal-only commands. The Claude app sends them as text that skips command handling (`queueSkipSlashCommands: true` in the transcript).

So each reaches the model as an ordinary prompt and the session keeps running. The only way to stop a session from the Claude app's side was Stop in Spanwire. The idle stop (ADR 0021) can't fill that gap: a session left alone for an hour is not one its owner wants ended. On the coordinator it is now a 24-hour fallback. How can a person end a driven session from the Claude app?

## Considered Options

- A `UserPromptSubmit` hook the station gives every driven session: the station's own binary, which blocks the prompt and asks the station to stop the session.
- The station watches each session's transcript and stops the session when a user message is only one of the commands (as it catches a `/clear`, ADR 0016).
- Docs only: say the commands work from Spanwire, and from the Claude app you stop the session in Spanwire.

## Decision Outcome

Chosen option: "A `UserPromptSubmit` hook". Claude Code runs this hook on every prompt, whichever client sent it, before the model sees it. Prompts from the Claude app reach it too: the coordinator's Passageway hook adds context to them.

- The station hands Claude Code the settings `{"hooks":{"UserPromptSubmit":[…]}}`. The ACP runner passes them as `_meta.claudeCode.options.settings`, and the adapter gives them to Claude Code as its flag settings. The stream-json runner passes them as `--settings`. They come on top of the session's own settings, and the person's hooks still run.
- The hook's command is `'<station binary>' app-stop '<data dir>/app-stop'`, quoted for the shell Claude Code runs it in. It reads the hook's input. A prompt that is only `/exit`, `/quit` or `/stop` (the same check as #56, `appstop.Ends`) is blocked, so the model never answers it, and the Claude app shows "Stopping this session…". The hook then leaves an empty file named by the session id in the folder. Any other prompt passes untouched, and so does input the hook can't read: it never keeps a person from talking to their session.
- The station watches the folder (fsnotify), removes each request and stops that session as Stop does, if it drives it. The log says `driven session: stopping it on a command from the Claude app`. Requests left from before the station started are dropped: the session may have been resumed since.
- The folder is the station's data folder, readable by its user only. A request carries nothing but a session id, which must look like one. Only that user can leave a request, and that user can already end the session's process.

### Consequences

- Good, because the command costs no turn: the prompt is blocked before the model sees it, and nothing new reaches the wire.
- Good, because a session stops the same way from every side: Stop in Spanwire, a command from Spanwire, a command from the Claude app.
- Bad, because the station's binary runs once per prompt in every driven session. It is short-lived and only reads its input.
- Bad, because a session that is already running gets the hook only when its process starts again (a reload, a resume, a new session).
- Bad, because the hook names the binary by its path when the session starts. If an upgrade moves the binary (a Homebrew version folder), the hook fails until the session's process restarts. A failing hook doesn't block the prompt: it reaches the model as before.

### Confirmation

Unit tests in `internal/appstop`: which prompts end a session; the hook blocks them and leaves the request, and lets other prompts pass; its command survives a shell with spaces and quotes in the paths; the watch drops old requests and stops the session of a new one. The runners hand on the settings (`TestSettingsInSessionMeta`, `TestSettingsFlag`). Checked by hand with Claude Code 2.1.333: `claude -p --settings '<the hook>' " /stop"` ends with `UserPromptSubmit operation blocked by hook`, zero turns and no cost, and leaves the request named by the session id.
