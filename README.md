# Spanwire Station

The station connects a server to [Spanwire](https://github.com/Spanwire/spanwire), so Spanwire can start Claude Code sessions there, wake them, see what each one is doing, and stop the finished ones.

It is a small Go binary that runs as a service on each server, as the user whose sessions it manages. It keeps one connection out to Spanwire, so a server needs no public address, and it carries out only a fixed set of actions: start, wake, stop, clean up, close leftover tmux sessions, refresh.

Underneath, it is a thin layer over Claude Code's own background sessions (`claude --bg`, `claude agents`, `claude stop`). A session's state comes from Claude Code's own files: **working**, **needs you** (it asked something, or answered recently), **unsaved work**, **PR open**, or **done** (idle for a while, everything pushed, its pull requests merged).

- Decisions: [docs/adr/](docs/adr/)

Licence: all rights reserved, until Spanwire's licence is settled.
