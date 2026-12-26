---
status: proposed
date: 2026-12-26
decision-makers: Marcel Bruckner
---

# A station restarts itself when its program on disk is replaced

## Context and Problem Statement

After `brew upgrade` or `apt-get install` replaces the station's program, the old program goes on running until somebody restarts every station by hand (Spanwire/station#112, https://github.com/Spanwire/station/issues/112). Sessions run in processes of their own, so ending the station and letting its service start it again loses nothing. How does the station notice the upgrade and restart itself?

## Decision Outcome

The station watches its own program file, and when the file was replaced it ends itself so its service starts the new program.

- At start the station notes its program: the name it was called by on PATH (`service.Executable`), resolved with `filepath.EvalSymlinks`, because a package upgrade repoints that link — Homebrew's `bin/station` survives an upgrade, the Cellar path behind it does not. Every minute it looks again: the resolved path, the size and the modification time.
- The program counts as replaced when the resolved path, the size or the modification time differs from the start, and two looks in a row agree on the new one, so a file still being written never counts. A file that is missing doesn't count either.
- On a replacement the station logs one line with the version it runs, waits at most 10 minutes for nothing to be on its way, then ends itself the way a stop ends it: it sends SIGTERM to its own process. The service manager's signal handler ends the station's context, the commands in progress finish, the process exits cleanly, and the manager starts the new program — systemd with `Restart=always`, launchd with `KeepAlive`. Cancelling the context alone would not do: the service manager waits for a signal before it stops the program, so the process would live on and the manager never start the new one.
- The station looks at the file itself instead of waiting to be told: a package manager has no channel to a running station, and no hook of one covers the stations installed by hand or with `go install`. Only the station knows its program's path and whether it is busy.
- The supervisor's process (`station sessions`) does not do this: it holds the running driven sessions, and restarting it would end them — its unit restarts only after a failure for exactly that reason. A station restart does not end sessions: they belong to Claude Code, not to the station.
- Only a station run as a service at a released version does this. A station run by hand, or built from a checkout (the version "dev"), is left alone: nothing replaces its program, and ending it would cut off whatever it is doing. The watch lives and dies with the station's context, so a plain stop ends it too.

### Consequences

- Good, because an upgrade needs no restart by hand: the new program runs within about a minute of the upgrade, and the station's own log says which version it left.
- Good, because sessions run in processes of their own, so ending the station loses nothing, and the restart goes through the same stop path as any other: commands in progress finish, and the process exits cleanly.
- Good, because the watch is tied to the station's context: a station stopped by hand ends the watch with it, and a station run by hand or from a checkout never starts one.
- Bad, because detection takes up to a minute — the look interval — plus one more agreeing look, so the new program starts up to about two minutes after the upgrade.
- Bad, because the wait for quiet has no real signal in production yet: nothing outside the station's loop counts a command in progress, and the driver is built inside `station.Run`, so the watch cannot ask it. The shutdown itself waits for the loop's commands to finish, so the wait is a hook for a signal that does not exist yet, and work the loop does not track is unseen by it.