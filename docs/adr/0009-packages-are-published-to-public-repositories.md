---
status: accepted
date: 2026-12-04
decision-makers: Marcel Bruckner
---

# Packages are published to Spanwire's public tap and apt repository

## Context and Problem Statement

ADR 0005 chose Homebrew and `.deb` packages, but left open where they are served from: a `.deb` was a download from the release, and the cask needed a personal access token to push to the tap. People should install a station once and then get updates with `brew upgrade` and `apt upgrade`, and a release must not depend on a person's token.

## Decision Drivers

- Updates arrive through the system's package manager, without downloading anything by hand.
- A release is one tag; no person's credentials are involved.
- Nothing to run or pay for beyond GitHub.

## Considered Options

- An apt repository on GitHub Pages (`Spanwire/apt`), signed with a key of its own, and the cask pushed to `Spanwire/homebrew-tap`, both over deploy keys.
- A hosted package service (Cloudsmith, packagecloud).
- An apt repository on a server of our own.

## Decision Outcome

Chosen option: "GitHub Pages and deploy keys". A tag `vX.Y.Z` makes the GitHub release with GoReleaser, which also pushes the cask `Casks/station.rb` to `Spanwire/homebrew-tap` with the tap's deploy key (secret `HOMEBREW_TAP_SSH_KEY`). Then the `apt` job downloads the release's `.deb` packages, adds them to a checkout of `Spanwire/apt` with `scripts/publish-apt.sh` (`apt-ftparchive`, suite `stable`, component `main`, amd64 and arm64), signs `Release` with the repository's key (secret `APT_SIGNING_KEY`; `InRelease` and `Release.gpg`) and pushes with that repository's deploy key (`APT_REPO_SSH_KEY`). GitHub Pages serves it at https://apt.spanwire.app (a CNAME to `spanwire.github.io`, not proxied by Cloudflare; https://spanwire.github.io/apt redirects there). A prerelease (`v1.2.3-rc.1`) gets the GitHub release only.

The keys are also kept in 1Password (Business, "Spanwire station release keys"), so they survive the machine that made them.

### Consequences

- Good, because `brew upgrade` and `apt upgrade` bring every new station, and a release needs nobody's token.
- Good, because the apt repository is plain files in a public repository: every change to it is a commit.
- Bad, because `pool/` keeps every version in Git; at a few megabytes per release this is fine for years, and old versions can be pruned (ADR 0018 keeps three).
- Bad, because the address is GitHub's until `apt.spanwire.app` points at the Pages site; GitHub then redirects the old address, so existing installs keep working.
- Bad, because the packages are only downloadable while this repository is public (station is open source since 2026-12-04).
