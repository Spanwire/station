---
status: accepted
date: 2026-12-02
decision-makers: Marcel Bruckner
---

# One hub for sign-in, page and MCP; a station on each server that connects out to it

## Context and Problem Statement

Marcel works through Claude Code sessions on several machines (the homelab's coordinator, his Mac). Starting a session, seeing which ones run and what they are doing, and stopping finished ones needs a terminal on each machine. He wants one page, one address and one claude.ai connector for all of them, live.

## Decision Drivers

- One sign-in and one address, whatever the number of servers.
- A server behind a router must work without a public address.
- What runs as root on a server must be small and do only a fixed set of things.

## Considered Options

- One hub; a small station per server that keeps one connection out to the hub.
- A page and a sign-in per server, one of them also showing the others.
- Spanwire as the hub.

## Decision Outcome

Chosen option: "one hub, stations that connect out". The hub (`hub/`, Next.js on next-app-kit, Docker) holds the sign-in, the page, the MCP connector, the REST API and the list of stations. A station (`station/`) runs on each server as the user whose sessions it manages, works out each session's state from Claude Code's own files, and keeps one outbound connection: a Server-Sent-Events stream of commands from the hub, POSTs of snapshots and results to it. It carries out only `start`, `stop`, `cleanup`, `kill_tmux` and `refresh`, and never listens on the network. With one server, hub and station share the machine.

### Consequences

- Good, because a second server is one install command, with no address, page or sign-in of its own.
- Good, because the web-facing code never holds a shell: the hub can only ask a station for its fixed actions.
- Bad, because whoever gets into the hub directs every station: the hub's sign-in is the gate for all of them (ADR 0004).
- Bad, because the hub is a single place: when it is down, no station can be reached (Claude Code itself keeps working).
- Spanwire can later talk to the hub, or the hub to Spanwire, so a coordinator agent there can start sessions on any station; nothing in the first version depends on it.
