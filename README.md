# Spanwire Station

The station connects a server to [Spanwire](https://github.com/Spanwire/spanwire), so Spanwire can start Claude Code sessions there, wake them, see what each one is doing, and stop the finished ones.

It is a small Go binary that runs as a service on each server, as the user whose sessions it manages. It keeps one connection out to Spanwire, so a server needs no public address, and it carries out only a fixed set of actions: start, wake, stop, remove a stopped session, clean up, close leftover tmux sessions, refresh.

Underneath, it is a thin layer over Claude Code's own background sessions (`claude --bg`, `claude agents`, `claude stop`). A session's state comes from Claude Code's own files: **working**, **needs you** (it asked something, or answered recently), **unsaved work**, **PR open**, or **done** (idle for a while, everything pushed, its pull requests merged).

## Install

1. Get the binary:
   - **Mac:** `brew install spanwire/tap/station`. Updates come with `brew upgrade`.
   - **Debian, Ubuntu:** from Spanwire's apt repository, so updates come with `apt upgrade`:

     ```sh
     sudo install -d -m 755 /etc/apt/keyrings
     curl -fsSL https://spanwire.github.io/apt/spanwire-archive-keyring.gpg | sudo tee /etc/apt/keyrings/spanwire.gpg >/dev/null
     echo "deb [signed-by=/etc/apt/keyrings/spanwire.gpg] https://spanwire.github.io/apt stable main" | sudo tee /etc/apt/sources.list.d/spanwire.list
     sudo apt update && sudo apt install spanwire-station
     ```

   - **Anything else:** the archive for your system from the [releases](https://github.com/Spanwire/station/releases).
2. Run `claude` once in the folder new sessions should start in, and accept the trust prompt.
3. In Spanwire, add a station and copy its token (`sta_…`). Then, as the user whose sessions the station manages:

   ```sh
   read -rs STATION_TOKEN && export STATION_TOKEN   # paste the token; it stays out of your shell history
   station install --url https://spanwire.example.org --start-dir ~/work
   ```

   `--token -` reads the token from stdin instead. On macOS, run it without `sudo`. The address must be https (plain http only to `localhost`); for a test before TLS is set up, `--allow-http` also permits plain http to a Spanwire on the local network (private, loopback or link-local addresses), and the station warns on every start that the token travels unencrypted.

   This saves `~/.config/spanwire-station/config.json` (`/etc/spanwire-station/config.json` for root), readable only by you, and runs the station as a service: a systemd unit on Linux (a user unit when not root; `sudo loginctl enable-linger $USER` keeps it running after you log out), a launchd agent on macOS. `--done-after 2h` sets how long a session must be idle, with nothing open, to be done.

### Several Claude Code setups on one machine

When one user runs several Claude Code setups, each through its own command with its own configuration folder (say a script `work-claude` that runs Claude Code with `CLAUDE_CONFIG_DIR=~/.claude-work`), install one station per setup, each with its own token from Spanwire and its own name:

```sh
station install --name work --claude work-claude --claude-config-dir ~/.claude-work \
  --url https://spanwire.example.org --start-dir ~/work
```

- `--name` (lowercase letters, digits and dashes, at most 32) gives the station its own configuration file, `~/.config/spanwire-station/<name>.json` (`/etc/spanwire-station/<name>.json` for root), and its own service, `spanwire-station-<name>`. `status`, `uninstall`, `run` and `snapshot` take the same `--name`. Without it, the default station, as above.
- `--claude` is the command the station runs instead of `claude` from PATH: a name on PATH or a path to an executable file. A shell alias or function won't do; put it in a script.
- `--claude-config-dir` is the folder the setup keeps its configuration, sessions and transcripts in, `~/.claude` by default. The station reads sessions from there, and passes it to every `claude` it runs as `CLAUDE_CONFIG_DIR`. Run the command once in the start folder and accept the trust prompt, as for step 2.

Why: [ADR 0007](docs/adr/0007-one-station-per-claude-code-setup.md).

### Commands

- `station status`: the configuration (token cut short) and whether the service runs.
- `station snapshot`: what the station would send to Spanwire, as JSON, without connecting.
- `station uninstall`: stops and removes the service and its configuration (`--keep-config` keeps it).
- Logs on Linux: `journalctl -u spanwire-station` (root) or `journalctl --user -u spanwire-station`; `spanwire-station-<name>` for a named station.

## Development

Go is not needed on the machine: `docker run --rm -v "$PWD":/src -w /src/station golang:1 go test -race ./...`, from the repository root (the tests read the wire fixtures in `testdata/wire/`). A tag `v*` releases every channel with GoReleaser (`.goreleaser.yaml`); the Homebrew cask is published only when the `HOMEBREW_TAP_GITHUB_TOKEN` secret is set.

- Decisions: [docs/adr/](docs/adr/)

## Licence

Spanwire Station is free software under the [GNU General Public License v3.0 only](LICENSE) (`GPL-3.0-only`), so you can read exactly what you install on your machines. You may change it and run your changed station as you like; whoever distributes a changed station must publish its source under the same licence.

Spanwire, the hub stations connect to, is not covered by this licence.

Contributions are welcome: see [CONTRIBUTING.md](CONTRIBUTING.md); a pull request from outside needs the [contributor licence agreement](CLA.md). Vulnerabilities: [SECURITY.md](SECURITY.md).
