---
status: accepted
date: 2026-12-24
decision-makers: Marcel Bruckner
---

# A resumed session's gone folder is made again, inside the station's folders

## Context and Problem Statement

Spanwire gets an Archive for stopped sessions (Spanwire #337): an archived driven session stays on the station, no `claude rm` (ADR 0010) and no `session/delete`, so a prompt later resumes it. Claude Code finds a conversation by its folder (`<config>/projects/<escaped cwd>/<id>.jsonl`), and a resume runs in the folder the session started in. Folders go away meanwhile: a task clone or a worktree is removed once its pull request merged. A resume then fails at the folder check (`no such folder`), and the conversation can't be continued although Claude Code still has it. Should the station make the folder again, and how?

## Decision Drivers

- The station's boundary holds (ADR 0017, 0025): nothing is created outside the station's folders, and a link inside them that points out is refused, as `agent.CheckFolder` refuses it.
- No action, no path and no command from Spanwire: the station decides from what it recorded itself (CLAUDE.md, ADR 0012).
- No secret in the registry: a remote URL's user and password are never kept.
- Every command goes through `internal/run` as an argument vector.

## Considered Options

- Make the folder again on resume: a clone of the origin and branch the station recorded when the session stopped, else an empty folder.
- Only an empty folder.
- Refuse the resume, as now, and let the person make the folder.

## Decision Outcome

Chosen option: "make the folder again on resume", because an archived session should go on where it was, and its work most often lives in a clone of a repository that is still on GitHub.

- **On stop** (`Driver.ended`, every way a driven session stops), the station reads `git -C <folder> remote get-url origin` and `git -C <folder> branch --show-current` and keeps them in the session's registry entry as `origin` and `branch`, the URL without its userinfo. A folder that is no checkout, or gone, keeps what was read before. A `/clear`'s new session takes them over.
- **On resume**, before the runner checks the folder: a folder that does not exist is made again when the nearest part of its path that exists, symlinks resolved, lies in one of the station's folders as they are now. With an origin, `git clone --branch <branch> -- <origin> <folder>`; when that fails (the branch was deleted after its merge), `git clone -- <origin> <folder>`; without an origin, or when both fail, an empty folder (0755). Outside the roots nothing is made and the resume is refused as before. A branch or origin that starts with `-`, and an origin with a transport helper (`::`), is never passed to git. Each clone goes into a new folder beside the session's, renamed to it once the clone succeeded and removed otherwise, so a clone killed at its timeout never leaves a half checkout as the session's folder. Clones run with `GIT_TERMINAL_PROMPT=0` and up to two minutes together, under the 150 s Spanwire waits for a prompt's echo or a reload's answer, since the resume holds the prompt; a clone that takes longer is given up and the folder made empty. What was done is logged.
- No wire change: the hub's Archive is only a session that is not removed.

### Consequences

- Good, because an archived session resumes after its clone was removed, with its repository and, while the branch exists, its branch.
- Good, because the boundary is the same as for a start: nothing is made outside the roots.
- Bad, because a clone holds only what was pushed: uncommitted or unpushed work that was deleted with the folder is gone, and a clone of the default branch is not where the session left off.
- Bad, because a prompt to such a session waits for the clone, and a repository too big to clone in two minutes comes back as an empty folder.
- Neutral: the clone uses the machine's git credentials, as the person's own clone did.

### Confirmation

`internal/driver/recreate_test.go`: a stop records the origin without its userinfo and the branch; a resume of a session whose folder is gone makes it again empty, or clones it with a faked git (the branch first, then the default branch, each beside the folder and renamed to it); a clone that fails halfway leaves nothing; nothing is made outside the roots, through a link out of a root either; an origin that would be an option or a transport helper is not cloned.

## More Information

Spanwire #337 (https://github.com/Spanwire/spanwire/issues/337). ADR 0010 (removing with `claude rm`), 0012 (driven sessions), 0017 and 0025 (the boundary and the station's folders).
