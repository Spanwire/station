---
status: accepted
date: 2026-12-02
decision-makers: Marcel Bruckner
---

# Native installs with GoReleaser, Linux and macOS first

## Context and Problem Statement

People should get a station the way they get other tools: download it, or install it with Homebrew, apt or a Windows package manager, and have it run as a service. Which channels, and how are they built?

## Decision Drivers

- One tag in CI builds every channel; nothing is built by hand.
- No runtime to install first.
- Start with the systems in use (Linux servers, Macs) and add others when someone needs them.

## Considered Options

- GoReleaser, with channels added one at a time.
- Hand-written release scripts per channel.

## Decision Outcome

Chosen option: "GoReleaser". One tag builds the binaries for Linux and macOS on amd64 and arm64, with checksums. The first channels are:

- archives on the GitHub release;
- a Homebrew formula in `Spanwire/homebrew-tap`;
- `.deb` packages.

The station installs itself as a service with `station install`: a systemd unit on Linux and a launchd agent on macOS (`kardianos/service`, which also covers Windows services).

Windows (winget, Scoop, Chocolatey) and `.rpm` follow when someone needs them. Windows first needs a check that `claude --bg` and `claude agents --json` work there (ADR 0003).

### Consequences

- Good, because a release is one tag, and adding a channel is a few lines of GoReleaser configuration.
- Bad, because a macOS binary downloaded outside Homebrew must be signed and notarized, or macOS blocks it. That needs an Apple Developer account (99 USD a year). Until then, Homebrew is the way to install on a Mac.
- Bad, because `.deb` packages need an apt repository to be served from, either hosted or self-run. Until then they are downloads.
- Bad, because Windows downloads warn without a code-signing certificate, which is why Windows waits.
