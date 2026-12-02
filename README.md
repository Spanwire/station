# Spanwire Station

One place for the Claude Code sessions on all your servers.

- **The hub** is one web app at one address: sign in, see every Claude session on every connected server with what it is doing and how long, start a new one (with or without a first request), stop one, and clean up the ones that are really finished. The same works from a Claude chat through its MCP connector.
- **A station** runs on each server, as the user whose sessions it manages. It keeps one connection out to the hub, so a server needs no public address, and it only ever starts, stops and cleans up sessions.

A session's state comes from Claude Code's own files: **working**, **needs you** (it asked something, or answered recently), **unsaved work**, **PR open**, or **done** (idle for a while, everything pushed, its pull requests merged).

- Install: [docs/install.md](docs/install.md)
- Decisions: [docs/adr/](docs/adr/)

Licence: all rights reserved, until Spanwire's licence is settled.
