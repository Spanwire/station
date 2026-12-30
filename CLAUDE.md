# CLAUDE.md

Spanwire Station: the Go binary on each server that lets Spanwire start, wake, watch and stop Claude Code sessions there. Spanwire is the hub (sign-in, page, MCP, REST); this repository is only the station. Why: `docs/adr/`.

Before designing anything, read where Spanwire is heading and what it stands for: the vision and values in Spanwire/docs (`docs/vision.md`, `docs/values.md`; https://docs.spanwire.app/vision/). The station is where boundaries are enforced (V13) and what it may relay and listen on is V11. A design a value rules out is raised before it is built; a value the vision has outgrown is changed there, not followed. The plan is `docs/roadmap.yml` in Spanwire/docs.

How the system is built and who is responsible for what: the arc42 pages in `Spanwire/architecture` (private). Read them before designing; a change to a building block, an interface, a responsibility or a risk written there links its pull request there.

## Commands

- Go is not installed on the coordinator; use the image from the repository root, which must be mounted because the tests read `testdata/wire/`: `docker run --rm -v "$PWD":/src -w /src/station golang:1 go test -race ./...` (and `go vet ./...`, `go build ./cmd/station`).
- Format: `gofmt -w` through the same image; `npx prettier@3 --write .` for Markdown and YAML.
- The Ansible role (`ansible/`, ADR 0049): `ansible/tests/run.sh debian:13 worker` tries it in a throwaway container; never run it against a real machine, this one included. `ansible-lint` runs in `ansible/`, with the collection installed.

## Rules

- Sessions start with `claude --bg` and are listed with `claude agents --json`; never drive a terminal or tmux to run Claude (ADR 0003); `take_over` only ends a terminal session's `claude` (ADR 0014). Driven sessions are the exception: the station runs them through the ACP adapter or stream-json, behind `internal/agent` (ADR 0012, 0013).
- Spanwire owns the wire. Its fixtures pin it; until Spanwire carries them, the copy in `testdata/wire/` does. A wire change goes to Spanwire first (ADR 0004).
- A station carries out only its fixed actions (`start`, `stop`, `wake`, `remove`, `cleanup`, `kill_tmux`, `refresh`, `settings`, `take_over`, `reload`, `wake_peer`, `update`, `finished`, `credential`; through the local door only, `acp`, `history`, `replay`, a driven `start`, `approve` and `refuse`; the hub's stream lets through only the hub's actions, `hubActions`, and refuses any other) and, from the hub, the ACP methods `Actions.ACP` maps onto them (`session/new`, `session/prompt`, `session/cancel`, `session/set_mode`, `session/set_config_option`, `session/load`, `session/close`, `session/delete`, Spanwire's extension `_spanwire.app/remote_control` (ADR 0034) and answers to an agent's requests; protocol 12, ADR 0027). Never add an action that takes a command or a path. `wake_peer` sends one wake-up packet to UDP port 9 of the station's own broadcast address, and nothing anywhere else (ADR 0043). `update` takes no arguments: the station runs the package manager that installed it, with fixed arguments (ADR 0047). `finished` names sessions and nothing else: which of their working copies go is the station's own decision, by the rules in `internal/copies` (ADR 0048); a new rule or an entry in its list of build output needs a test that fails without it. `credential` gives a running driven session its task's repository token, or takes it, and nothing else: the station checks it is one repository's, keeps it in memory only and hands it to that session's git alone (ADR 0059). ACP reaches a session only through the filter (`internal/agent/filter.go`, ADR 0012); widen the filter only with a decision.
- Every external command a station runs goes through `station/internal/run` as an argument vector, never a shell.
- An agent token from Spanwire (`start`'s `mcp`, ADR 0011; a resume's session token, ADR 0012) goes only to that session's agent: never into a file (the registry included), a log or a result.
- Code, identifiers, logs and docs are English.
- How to install and use the station is documented in `Spanwire/docs` (https://docs.spanwire.app/stations/), not here; the README keeps a two-line install. A pull request that changes how the station is used (commands, flags, install, packages) links its docs pull request there.
- A field added to the administrator's file (ADR 0037) also goes into the role: `ansible/roles/station/vars/main.yml`, `meta/argument_specs.yml`, its README, and the oldest station that knows it.
- Licence: GPL-3.0-only (ADR 0008). An outside pull request is merged only after its author accepted `CLA.md`; the `CLA` check says so.
- Releases: tag `main` with a headline, `git tag -a vX.Y.Z -m "<what it brings>" && git push origin vX.Y.Z`; the release carries an SBOM per archive and a provenance attestation (`SECURITY.md`).
- Specs and plans (`docs/superpowers/`, `.superpowers/`) are never committed. Decisions go to `docs/adr/`.
- Merge only when Marcel says so, except Dependabot's patch and minor updates, which merge themselves once CI passes.
