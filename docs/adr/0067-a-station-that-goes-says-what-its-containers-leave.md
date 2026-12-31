---
status: accepted
date: 2026-12-31
---

# A station that goes says what its containers leave

## Context

Removing a station in Spanwire revokes its token, and `spanwire uninstall` removes its services. Neither touched the sessions' containers and volumes (ADR 0065): a container kept running with the model login, and work that was on no remote sat in a volume nobody knew of (https://github.com/Spanwire/station/issues/241).

## Decision

- At each refused token (401) the station stops the sessions that run in containers. Their volumes stay, so a station installed again can resume them. A 401 from anything else than a revocation costs a stop, never a file.
- `spanwire uninstall` names the volumes of its own sessions with what each holds that is on no remote, and removes them only after a yes at the terminal. With no terminal they stay, and it prints the command that removes them.
- Volumes of another station of the same user, and any the registry doesn't name, are left alone.

## Consequences

- After a revocation the volumes, and the model login in them, stay on the machine until someone removes them; nothing in Spanwire shows them any more.
- A 401 with another cause, a proxy or a fault of the hub, stops sessions in containers in the middle of their work. They have to be resumed.
- `spanwire uninstall` can ask a question, so a script that runs it with a terminal waits for the answer.
- A volume whose registry entry is lost is named by neither of the two, and only `podman volume ls` shows it.
