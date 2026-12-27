---
status: proposed
date: 2026-12-27
decision-makers: Marcel Bruckner
---

# Released stations let Spanwire's app in

## Context and Problem Statement

The local door lets in only an app signed with the Team ID and identifier the station was built with (ADR 0017). Releases set neither, because Spanwire had no Apple Developer account, so a Mac with the app needed a station built by hand, which no package manager updates. The account is active since 26 December 2026. How does the station Homebrew installs work with the app (https://github.com/Spanwire/station/issues/206)?

## Considered Options

- The release build sets the two values (chosen).
- Wait until the station itself is signed and notarized: the door checks the app's signature, not the station's, so it doesn't depend on that.
- Read the values from the station's configuration: then whoever writes that file chooses which app gets in.

## Decision Outcome

`.goreleaser.yaml` sets `door.TeamID` to the team of Spanwire's Apple Developer account and `door.AppID` to `app.spanwire.native`, the Mac app's identifier. Neither is a secret: every app signed by the team shows both. A build from a checkout still sets neither and lets nobody in.

If the app's team or identifier changes, a release of the station comes first; until a Mac has it, its door stays closed to the new app.

### Consequences

- Good, because a Mac with the app uses the same station as every other machine, and it can be updated from Spanwire.
- Bad, because every connected released station on a Mac now lets the app in, where its door refused everybody before. That is what ADR 0017 decided; starts and approvals keep their rules.
- Neutral, because the station itself is still not notarized: the cask goes on removing the quarantine attribute (ADR 0005), and #206 stays open for it.

### Confirmation

CI's goreleaser job fails when a macOS binary doesn't hold both values. That the door opens is tried with the released station and the Mac app on a real Mac before that Mac leaves its own build.
