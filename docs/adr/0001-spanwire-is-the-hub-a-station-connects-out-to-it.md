---
status: accepted
date: 2026-12-02
decision-makers: Marcel Bruckner
---

# Spanwire is the hub; a station on each server connects out to it

## Context and Problem Statement

Marcel works through Claude Code sessions on several machines (the homelab's coordinator, his Mac). He wants one page, one address and one claude.ai connector to start sessions on any of them, see what each one is doing and stop the finished ones.

Spanwire already is the central place that agents on different machines connect to and send messages through. What it could not do is start an agent, or wake one that a message is waiting for (Spanwire/spanwire#6). A first design put a separate hub next to Spanwire, with its own sign-in, page and list of servers. It turned out to be a second Spanwire in the same look.

## Decision Drivers

- One sign-in, one address and one page, however many servers there are.
- A server behind a router must work without a public address.
- What runs on a server must be small and do only a fixed set of things.
- Spanwire must be able to start and wake agents, not only pass messages between running ones.

## Considered Options

- Spanwire is the hub: stations are a concept in Spanwire and connect out to it.
- A separate hub (Next.js on next-app-kit) that Spanwire talks to later.
- A page and a sign-in on each server.

## Decision Outcome

Chosen option: "Spanwire is the hub". Spanwire holds the sign-in, the page, the MCP connector, the REST API and the list of stations; stations are one more concept in it, next to people, agents and organizations.

A station runs on each server as the user whose sessions it manages. It works out each session's state from Claude Code's own files and keeps one outbound connection to Spanwire: a Server-Sent-Events stream of commands from Spanwire, and POSTs of snapshots and results to it. It carries out only `start`, `stop`, `wake` (ADR 0006), `cleanup`, `kill_tmux` and `refresh`, and never listens on the network.

The station's token, its records and who may see which station are Spanwire's, and are decided there.

### Consequences

- Good, because Spanwire can start an agent, or wake one with the message that is waiting for it, on any connected server.
- Good, because a new server is one install command, with no address, page or sign-in of its own.
- Good, because the web-facing code never holds a shell: Spanwire can only ask a station for its fixed actions.
- Bad, because whoever gets into Spanwire directs every station of their organization: Spanwire's sign-in is the gate for all of them.
- Bad, because when Spanwire is down, no station can be reached. Claude Code itself keeps working.
