---
status: proposed
date: 2026-12-27
decision-makers: Marcel Bruckner
---

# A station reads whether Wake-on-LAN is on, without root

## Context and Problem Statement

A station can be woken through another one in its network (ADR 0043), but nobody knows beforehand whether its network card would react: a person learns it 5 minutes after asking (https://github.com/Spanwire/spanwire/issues/514). While the machine is on, its station could read the setting. The usual way on Linux, `ethtool`, shows it to root only, and a station runs as its user. How does it read it, and what does it do where it can't?

## Considered Options

- Read what every user may read, and say nothing where that isn't there (chosen).
- Run `ethtool` as root or with an extra right: a new privilege for one hint.
- Switch Wake-on-LAN on as well: that changes the machine's settings, which only its owner does.

## Decision Outcome

- **Linux**: `/sys/class/net/<interface>/device/power/wakeup`, which the card's driver keeps with its Wake-on-LAN setting: `enabled` is true, `disabled` is false.
- **macOS**: the line `womp` of `pmset -g`, for the power source in use: 1 is true, 0 is false.
- **Anything else**, a container without the file for example, is null: not known.
- It is `network.wakeOnLan`, optional, so it needs no new protocol; the owner's switch for the network (ADR 0043) covers it too.

### Consequences

- Good, because it needs no right and no program the machine doesn't have.
- Bad, because the Linux flag isn't the card's setting itself: it also covers other ways to wake, and a driver may not keep it, so "on" is a good sign and no promise.
- Bad, because neither says what the BIOS or UEFI allows, and a Mac wakes from sleep only, not once it is shut down.

### Confirmation

`TestLinuxWakes` and `TestDarwinWakes` in `internal/lan`.
