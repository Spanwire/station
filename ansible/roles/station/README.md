# The role `spanwire.cli.station`

Sets up one Spanwire station: the package, its registration, what it may do, and its service. A second run changes nothing.

```yaml
- hosts: build_servers
  roles:
    - role: spanwire.cli.station
      vars:
        station_url: https://spanwire.example.org
        station_set_up_key: "{{ vault_station_set_up_key }}" # one key for all machines, from your vault
        station_folders: [/srv/work]
        station_opencode:
          command: /usr/local/bin/opencode
          baseUrl: http://127.0.0.1:8090/v1
          model: my-model
        station_tasks: { at_once: 1, hours: "19:00-07:00" }
```

## Before the first run

- **Claude Code** is installed and signed in for the station's user, and trusts the first of the folders: run `claude` there once. The role does neither.
- Node.js 22 or newer, `git`, `gh` and `tmux`, if the station should use them. OpenCode and Qwen Code are not installed by the role either.
- A Mac has Homebrew, and the station's user is signed in on its screen: the station runs in that session.

## Who it runs as

**The role runs as the user whose sessions the station manages**: the one Ansible signs in as, or the play's `become_user`. Root's station is a system service. Any other user's is a service of that user, which the role keeps running without a login on Linux.

Tasks that need root become root by themselves, so an ordinary user needs `sudo` (`--ask-become-pass` if it asks for a password): on Linux for the package, on both systems for the administrator's file. On a Mac don't use `become` for the play.

## Registering the station

A station is registered once, with one of two secrets. For many machines use a [set-up key](https://docs.spanwire.app/stations/install/#set-up-many-servers-with-one-key): a person makes one in Spanwire under **Stations**, **Set-up keys**, **New key**, and the same key, as `station_set_up_key` of each machine, from your vault, registers each one under its own name (`station_spanwire_name`, the host's short name by default). The role hands the key to `spanwire install` in its environment and never shows it. A key is read only while the machine has no station yet: a key that ended, was revoked or was used up needs a new one. One address registers at most 300 machines in 10 minutes.

For one machine you can instead use a token: in Spanwire, choose **Stations**, **Add station**, and put the token it shows into your vault as `station_token` of that machine. The role hands it to `spanwire install` on stdin and never shows it. A new station takes one of the two, not both. If the name is already taken in Spanwire, the role stops with that error: choose another `station_spanwire_name`.

A machine that has its station already needs no secret, whoever installed it: set `station_name` to its name, or to `""` if it was installed without one.

If the station is registered at another address than `station_url`, the role stops instead of moving it.

## Variables

| Variable                 | Default                                | What it is                                                                                                                                                                                                                                                                          |
| ------------------------ | -------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `station_url`            | required                               | Spanwire's address.                                                                                                                                                                                                                                                                 |
| `station_name`           | the host's short name in the inventory | The station's name on the machine: up to 32 lowercase letters, digits and dashes.                                                                                                                                                                                                   |
| `station_set_up_key`     | –                                      | One set-up key for many machines, made under Stations, Set-up keys. Belongs in a vault; instead of `station_token`, not with it.                                                                                                                                                    |
| `station_token`          | –                                      | The token of a new station. Belongs in a vault; instead of `station_set_up_key`, not with it.                                                                                                                                                                                       |
| `station_spanwire_name`  | the host's short name in the inventory | The name the new station gets in Spanwire when it registers with a set-up key. It must be free there.                                                                                                                                                                               |
| `station_folders`        | –                                      | All the folders sessions may work in; the first is where they start. A new station needs one.                                                                                                                                                                                       |
| `station_opencode`       | –                                      | OpenCode: `command`, `baseUrl`, `model`, and if needed `apiKey`, `allowCommands`, `images: true` (the model takes images) and `webSearch: "<provider>"` (the agent searches the web through that provider; off by default, since it sends the agent's words to an outside service). |
| `station_qwen_code`      | –                                      | Qwen Code: `command`, `baseUrl`, `model`, and if needed `apiKey`.                                                                                                                                                                                                                   |
| `station_tasks`          | –                                      | Limits on the tasks Spanwire hands out: `at_once`, `hours`.                                                                                                                                                                                                                         |
| `station_wake_on_lan`    | –                                      | `false` keeps the machine's network from Spanwire.                                                                                                                                                                                                                                  |
| `station_updates`        | –                                      | `false` keeps Spanwire from asking the station to update itself.                                                                                                                                                                                                                    |
| `station_working_copies` | –                                      | `"off"`, `keep` or `clean`: what may be removed of finished sessions' working copies.                                                                                                                                                                                               |
| `station_containers`     | –                                      | `true` runs new driven sessions in containers of their own. Needs rootless Podman 5 or newer on the machine, and a station that doesn't run as root. The role passes no Claude token.                                                                                               |
| `station_package_state`  | `present`                              | `latest` also updates an installed station.                                                                                                                                                                                                                                         |
| `station_claude`         | `claude`                               | The Claude Code command of a new station.                                                                                                                                                                                                                                           |
| `station_path`           | `[]`                                   | Folders ahead of the new station's `PATH`, such as that of a Node.js from a version manager.                                                                                                                                                                                        |

The types and every field are in [`meta/argument_specs.yml`](meta/argument_specs.yml); `ansible-doc -t role spanwire.cli.station` shows them.

## What the station may do

The variables from `station_folders` to `station_containers` go into [the administrator's file](../../../docs/adr/0037-a-set-up-tool-manages-a-station-with-a-file-only-root-writes.md), `/etc/spanwire-managed/<uid>/<name>.json`, which only root writes.

- **None has a default.** What you don't set stays as the person at the machine or the station itself has it. What you set replaces that.
- **The role writes the whole file.** A variable you remove goes from the file, and what a person approved on the machine holds again. With none of them set the role leaves an existing file alone: delete it yourself.
- With an `apiKey` the file can be read by the user's main group, on a Mac `staff`, which every user of the Mac is in.

## When it restarts the station

Only when the administrator's file changed. The sessions keep running: another service holds them, and the role never touches that one. After an update of the package a station from 0.20.0 on takes up its new program by itself, within about two minutes; an older one is restarted by the role.

## What it doesn't do

- It doesn't remove a station: `spanwire uninstall --name <name>`.
- `station_claude` and `station_path` count only when a station is registered. To change them later, run `spanwire install` on the machine; it keeps what you don't name.
- `--check` works. On a fresh machine it can't look into the package, and Debian needs `python3-apt` for it.
