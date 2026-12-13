---
status: proposed
date: 2026-12-13
decision-makers: Marcel Bruckner
---

# The apt repository keeps the last three versions

## Context and Problem Statement

ADR 0009 publishes every release's `.deb` packages to `Spanwire/apt`, whose `pool/` kept every version. After 13 releases in 9 days the repository was 78 MB, about 6 MB per release (amd64 and arm64). GitHub Pages sites should stay under 1 GB, and every new version is only an `apt upgrade` away, so nobody needs the old ones in the apt index. How many versions does the apt repository keep?

## Decision Drivers

- `apt upgrade` brings the newest version; an older one is needed only to step back after a bad release.
- The index (`Packages`, `Release`) lists exactly what is in `pool/`, signed, after every release.
- Nothing is pruned by hand.

## Considered Options

- Keep the newest few versions in `pool/`, pruned by `publish-apt.sh` on every release.
- Keep only the newest version.
- Keep every version (ADR 0009 as it was).

## Decision Outcome

Chosen option: "keep the newest few", three by default. `scripts/publish-apt.sh` copies the release's packages into `pool/`, removes every version but the newest `APT_KEEP` (default 3; versions compared with `sort -V`, for all architectures at once), and then writes and signs the index from what is left. Every version stays downloadable from its GitHub release.

### Consequences

- Good, because `pool/` stays at about 18 MB, whatever the number of releases.
- Good, because `apt install spanwire-station=<version>` still steps back two releases.
- Bad, because a machine pinned to a pruned version can no longer install it from apt; it takes the `.deb` from the GitHub release.
- Bad, because pruning frees `pool/` but not the repository's Git history, which still holds every `.deb` ever pushed. Clones of the release job are shallow, so it doesn't slow publishing; the repository's size on GitHub keeps growing by about 6 MB per release. Its history is never rewritten: every published change stays a commit (ADR 0009).
