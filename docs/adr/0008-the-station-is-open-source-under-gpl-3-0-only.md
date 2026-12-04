---
status: accepted
date: 2026-12-04
decision-makers: Marcel Bruckner
---

# The station is open source under GPL-3.0-only

## Context and Problem Statement

A station runs on other people's servers and Macs, as the user whose Claude Code sessions it manages, and starts and stops those sessions on Spanwire's command. People who install it should be able to see what it does. Until now the repository was private and all rights were reserved. Under which licence, if any, is the station published, while Spanwire, the hub, stays private?

## Decision Drivers

- Anyone can read the code of what they install on their machines.
- Whoever distributes a modified station must publish its source, so no closed fork of it can be handed to others.
- Changing a station for one's own use stays free, without any duty to publish.
- The maintainer keeps the option to license the station under other terms later.

## Considered Options

- GPL-3.0-only.
- AGPL-3.0-only, like Marcel's hosted products.
- A permissive licence (MIT, Apache-2.0).
- Keeping it private.

## Decision Outcome

Chosen option: "GPL-3.0-only", decided by Marcel Bruckner on 2026-12-04. Its duty to publish applies when a station is distributed, not when it is run or changed privately, which is the line wanted. The AGPL's network clause is aimed at software offered as a service; a station is installed by its users, so it would add nothing but doubt. A permissive licence would allow closed forks; keeping it private would ask people to trust a binary they can't read. "Only", not "or later", as in Marcel's other copyleft repositories (`AGPL-3.0-only`).

Outside pull requests need the Apache Individual Contributor License Agreement (`CLA.md`), as Marcel's engineering conventions require for every repository under a copyleft licence. The repository follows the conventions' security setup: private vulnerability reports, secret scanning, CodeQL, a daily audit, and an SBOM and a build provenance attestation on every release.

### Consequences

- Good, because anyone can check what a station does before installing it, and report what they find.
- Good, because changes that others distribute come back as published source.
- Neutral, because code may move from the station into the closed Spanwire only because Marcel holds the rights to all of it; the contributor licence agreement keeps that true once others contribute.
- Bad, because an outside contribution waits for its author's agreement.
