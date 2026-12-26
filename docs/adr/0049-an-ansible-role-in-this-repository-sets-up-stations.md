---
status: proposed
date: 2026-12-26
decision-makers: Marcel Bruckner
---

# An Ansible role in this repository sets up stations

## Context and Problem Statement

Setting up a station is the same on every machine: the package, `station install`, the administrator's file (ADR 0037), a restart when that changed. Whoever runs several machines shouldn't write that role again (#114). A role for one private set of machines, two Macs, a Debian and an Ubuntu, has shown what it takes. Where does the public one live, what does it cover, and how does it stay right as the station changes?

## Decision Drivers

- The role follows `station install` and the administrator's file: a change there must not break it unseen.
- The machine sets what a station may do (V13): the role must not permit anything its operator didn't write down.
- No token or key in Ansible's output, on a command line, or in a file others can read.
- Little to learn and little to keep up.

## Considered Options

- A folder in this repository, installed from Git (chosen).
- A repository of its own, or a collection on Ansible Galaxy: a second place to change with every new field, and a release of its own. Publishing can still come later.
- No role, only documentation of the administrator's file.

## Decision Outcome

Chosen: "a folder in this repository". `ansible/` is the collection `spanwire.station` with one role, `station`, installed with `ansible-galaxy collection install git+https://github.com/Spanwire/station.git#/ansible/`. A field of the administrator's file and its variable come in the same pull request, and a release's tag names the role that fits it.

### What the role covers

- **The package, the registration, the administrator's file, the service.** Not Claude Code and its sign-in (#119), Node.js, OpenCode, Git's identity or checkouts: each operator has a way of their own for these.
- **It runs as the station's user** and becomes root only for single tasks. That is how `station install` works, on a Mac too, and it needs no variable for the user.
- **One variable for each field of the administrator's file**, none with a default, checked by `meta/argument_specs.yml`. A field that isn't set is left out of the file. With none set the role doesn't touch the file, so it never takes away what someone else wrote.
- **The first folder is the start folder.** The administrator's file has it that way, so a start folder of its own would be a second truth. A new station needs a folder: `station install` approves its start folder on a first install, so the role doesn't choose one.
- **The package is `present`, not `latest`,** so a second run changes nothing even when a release came out in between. Stations update themselves when asked (ADR 0047); `station_package_state: latest` is there for the rest.
- **It stops instead of guessing**: a station older than the fields it writes, one registered at another address, a new one without a token or folder. Moving a station to another Spanwire is a decision for a person.

### Restarting

A handler restarts the station when the administrator's file changed, at the end of the role and not of the play, so that a later role's failure can't leave the station on its old file. It never touches the service that holds the sessions. The design asked for a restart after an update of the package too. The role leaves that to the station, which since ADR 0042 and 0047 does it at a moment when nothing is on its way; a restart from outside could drop a prompt that just arrived. Only a station from before 0.20.0, which can't, is restarted.

### Secrets

The token goes to `station install` on stdin. The task has `no_log`, which would hide the reason of a failure as well: a second task prints the station's message with the token cut out. With a model server's key in it the administrator's file is written with `no_log` and mode 0640, readable by the user's main group.

### The set-up key

https://github.com/Spanwire/spanwire/issues/483 brings one key with which every machine registers itself. The hub has it; `station install` doesn't yet, and no pull request for it was open when this was written. The role supports a station that is registered already and a token per machine. The key will be one more variable, `station_set_up_key`, used in the same place as `station_token` and also only while the machine has no station. There is no variable that does nothing until then, and the role doesn't speak to the hub itself: how a machine keeps its install secret is the station's part.

### Consequences

- Good, because one pull request changes the station and its role, and CI tries the role with this checkout's station.
- Good, because an operator's settings say everything the station may do.
- Bad, because `ansible-galaxy` clones this whole repository to get one folder.
- Bad, because the role on `main` can know a field the released station doesn't. It then stops and says so; `station_working_copies` was such a field on the first day.
- Bad, because a variable that is taken away leaves the file only as long as another one is set. The last one leaves it as it was.
- Bad, because the steps for a Mac are not tried by CI, only parsed. The private role runs the same `launchctl` commands on two Macs, but it never registered a station there.
- Neutral, because Dependabot's updates of `ansible-core` and `ansible-lint` don't merge themselves: the workflow that tests them runs only for some paths, so it can't be a required check.

### Confirmation

`.github/workflows/ansible.yml`, when `ansible/`, the install command, the administrator's file, the services or the package change: `ansible-lint` with the production profile, and `ansible/tests/run.sh` in Debian 13 and Ubuntu 24.04 containers with systemd, as root and as an ordinary user, with the released station and with this checkout's. It checks a dry run on a fresh machine, that nothing is permitted without a variable, who may read the files, that a second run changes nothing, that a changed limit restarts the station and only it, each refusal, and that neither the token nor the key is in Ansible's output at `-vvv`. One of the runs uses the oldest ansible-core the collection allows: newer ones blank what the argument specs mark as secret, so only there does a missing `no_log` show. There is no hub behind it, so that Spanwire takes the station is not tested.
