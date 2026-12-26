---
status: proposed
date: 2026-12-26
decision-makers: Marcel Bruckner
---

# A station tells its network and wakes a switched-off machine in it

## Context and Problem Statement

Spanwire can't do anything with a station whose machine is switched off. A Wake-on-LAN packet starts such a machine, but it only travels inside its own network, so another station there has to send it (https://github.com/Spanwire/spanwire/issues/322; the hub's side is its ADR 0106). What does a station tell Spanwire for that, how does its owner turn it off, and how is it kept from becoming a way to send packets anywhere?

## Decision Drivers

- The station is where boundaries are enforced (V13): it doesn't rely on what the hub sends being right.
- Never an action that takes a command, a path, or an address to send to.
- No new privileges and no new program: the station runs as its user.

## Considered Options

- The station reads its own network and sends the packet itself, only to its own broadcast address (chosen).
- The station runs `wakeonlan` or `etherwake` where installed: another program to install, and `etherwake` needs root.
- The hub names the address to send to: then whoever holds the hub has a packet sender in every network.

## Decision Outcome

Protocol 16 adds an optional field and an action; a hub that doesn't know them ignores the field and never sends the action.

- **`station.network`** `{ mac, address, broadcast, gatewayMac }`, for example `00:00:5e:00:53:01`, `192.0.2.10/24`, `192.0.2.255`. It is the interface that holds the station's end of its connection to Spanwire, so of several networks the one that counts. For an IPv6 connection it is that interface's IPv4 network, since the packet is an IPv4 broadcast. There is none for an interface without a MAC address (a VPN, the loopback) or without a broadcast address (/31, /32).
- **The gateway's MAC address** tells two networks with the same private range apart. The station reads only what the system already knows (`/proc/net/route` and `/proc/net/arp`; on macOS `route -n get default` and `arp -n`) and sends nothing to find out. Systems forget it now and then: the last one known holds while the rest is the same.
- **When**: on a connection from another address at once, and every minute, apart from the snapshot, which never waits for it. A change sends a snapshot.
- **`wake_peer`** `{ mac, broadcast }` sends one packet: `ff` six times and the MAC address sixteen times, to UDP port 9 of the station's own broadcast address, from its own address. The station reads its network again first and refuses (`refused: …`) any other broadcast address, a MAC address that isn't one card's, and any argument it doesn't know, a port for example. It answers that the packet was sent; nobody answers a packet.
- **Who**: only a connected station (ADR 0017). A presence-only one takes no such command and says nothing of its network; a local one never connects.
- **The owner's switch**: `"wakeOnLan": false` in the station's configuration keeps the network from Spanwire and refuses `wake_peer`. One switch for both, as it is one question: whether this machine takes part. The administrator's file (ADR 0037) may name it, which replaces the configuration's; a file that can't be used turns it off. Installing again keeps it. Changing it takes a restart, like the other settings, and the next snapshot without a network takes it from Spanwire.

### Consequences

- Good, because it needs nothing to be set up on a station, and no rights beyond its user's.
- Good, because a hub that was taken over can make a station wake a machine next to it, and nothing else.
- Bad, because it is on by default for a connected station, so its MAC and private address reach Spanwire after an update without a question. Such a station already sends its host name, folders and sessions.
- Bad, because in a container with a network of its own the station reports that network, whose card is none that wakes. With the host's network it works.
- Bad, because a station that reaches Spanwire over a VPN, a local proxy or the loopback reports none, though its machine may have a network that could.
- Neutral, because the station doesn't check whether the card has Wake-on-LAN switched on: https://github.com/Spanwire/spanwire/issues/514.

### Confirmation

`internal/lan` tests reading (Linux, macOS), what is refused, and the packet's bytes. The one test that sends sends to a listener on the machine's own loopback. `internal/wire/protocol16_test.go` pins the wire with the hub's fixtures.
