# Spanwire Station

The station connects a server to [Spanwire](https://github.com/Spanwire/spanwire), so Spanwire can start Claude Code sessions there, wake them, see what each one is doing, and stop the finished ones.

It is a small Go binary that runs as a service on each server, as the user whose sessions it manages. It keeps one connection out to Spanwire, so a server needs no public address, and it carries out only a fixed set of actions: start, wake, stop, remove a stopped session, clean up, close leftover tmux sessions, refresh.

Sessions Spanwire drives are the station's own: it runs Claude Code through the [ACP adapter](https://github.com/agentclientprotocol/claude-agent-acp) (Node.js 22 or newer; without it, Claude Code's stream-json) and relays the Agent Client Protocol to Spanwire, so a person there sees each turn live and can prompt, cancel, switch the mode and answer permission prompts and questions. A second service holds those sessions across station upgrades. `--root` names the folders they may work in, `--allow-bypass` permits the mode that skips permission prompts, `--no-slash-commands` refuses prompts that run Claude Code's own commands (`/plugin` among them, which can install programs; on by default), and Spanwire can narrow these settings, never widen them; `--runner` picks `acp` or `stream-json`.

Underneath, it is a thin layer over Claude Code's own background sessions (`claude --bg`, `claude agents`, `claude stop`). A session's state comes from Claude Code's own files: **working**, **needs you** (it asked something, or answered recently), **unsaved work**, **PR open**, or **done** (idle for a while, everything pushed, its pull requests merged).

## Install

```sh
brew install spanwire/tap/spanwire-cli            # Mac; on Debian and Ubuntu: sudo apt install spanwire, from https://apt.spanwire.app
spanwire install --url https://spanwire.example.org --start-dir ~/work   # prints a code to approve in Spanwire
```

A machine with a set-up key from Spanwire sets itself up with nobody at a page: `SPANWIRE_SET_UP_KEY=…` (or `--set-up-key -` to paste it on stdin), and no token — Spanwire gives it its own station and token, no code to approve. The station keeps an install secret beside its configuration, so installing again renews the same station; `--station-name` chooses the name it gets in Spanwire. The key is refused next to a token and never goes on the command line: [ADR 0050](docs/adr/0050-install-takes-a-set-up-key.md).

A set-up tool such as Ansible sets a station's folders and its agents on a local model (OpenCode, Qwen Code), without a person to confirm, in a file only root can write: see the end of `spanwire --help` and [ADR 0037](docs/adr/0037-a-set-up-tool-manages-a-station-with-a-file-only-root-writes.md).

On Linux, `spanwire containers on` runs every new driven session in a container of its own, with rootless Podman and none of the machine's files: [ADR 0065](docs/adr/0065-driven-sessions-run-in-containers-of-their-own.md).

From your own computer, `spanwire add <ssh host> --start-dir '~/work'` adds a station to another machine over your SSH: it shows what it will run there and asks ([ADR 0051](docs/adr/0051-station-add-installs-a-station-on-another-machine-over-ssh.md)).

For many machines there is an Ansible role: [ansible/](ansible/README.md).

How pairing works (and `SPANWIRE_STATION_TOKEN` for unattended installs), the apt repository, several stations on one machine, updating and removing a station: **https://docs.spanwire.app/stations/**. `spanwire --help` lists every command.

## Development

Go is not needed on the machine: `docker run --rm -v "$PWD":/src -w /src/station golang:1 go test -race ./...`, from the repository root (the tests read the wire fixtures in `testdata/wire/`). A tag `v*` releases every channel with GoReleaser (`.goreleaser.yaml`); the Homebrew cask is published only when the `HOMEBREW_TAP_GITHUB_TOKEN` secret is set.

- Decisions: [docs/adr/](docs/adr/)

## Licence

Spanwire Station is free software under the [GNU General Public License v3.0 only](LICENSE) (`GPL-3.0-only`), so you can read exactly what you install on your machines. You may change it and run your changed station as you like; whoever distributes a changed station must publish its source under the same licence.

Spanwire, the hub stations connect to, is not covered by this licence.

Contributions are welcome: see [CONTRIBUTING.md](CONTRIBUTING.md); a pull request from outside needs the [contributor licence agreement](CLA.md). Vulnerabilities: [SECURITY.md](SECURITY.md).
