---
status: accepted
date: 2026-12-02
decision-makers: Marcel Bruckner
---

# The station has its own repository and releases; Spanwire owns the wire

## Context and Problem Statement

The station talks to Spanwire over a wire of a few messages: commands, snapshots and results. The two sides could live in one repository, so a change to the wire lands on both sides in one pull request, or in two, each with its own releases. And once stations are installed on other people's machines, they keep running whatever version they got while Spanwire moves on.

## Decision Drivers

- People install two things, `spanwire` and `station`, each with plain version numbers and its own release page.
- The wire must not drift between the two sides without a test failing.
- A station that is too old must be told so instead of failing quietly.

## Considered Options

- Its own repository, `Spanwire/station`, testing against the wire fixtures Spanwire owns.
- A `station/` folder in the Spanwire repository, released with prefixed tags.

## Decision Outcome

Chosen option: "its own repository". In the Spanwire repository, Go would need the station's tags to read `station/v0.3.0` and its install path to be `github.com/Spanwire/spanwire/station/cmd/station`; on its own it is `Spanwire/station`, version `v0.3.0`.

Spanwire owns the wire: its JSON fixtures and a protocol version live in the Spanwire repository. The station's CI tests against those fixtures at the Spanwire version it is built for. Every station sends its protocol version when it connects, and Spanwire answers a station it can't serve with "update this station" rather than a broken stream.

### Consequences

- Good, because each product has real releases with plain names.
- Good, because a wire change that breaks the station fails the station's CI against Spanwire's fixtures.
- Bad, because a wire change takes two pull requests, Spanwire's first. Until Spanwire carries the fixtures, a copy stays in this repository's `testdata/wire/`.
