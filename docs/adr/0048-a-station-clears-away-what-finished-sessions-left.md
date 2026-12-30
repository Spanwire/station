---
status: proposed
date: 2026-12-26
decision-makers: Marcel Bruckner
---

# A station clears away the working copies finished sessions left

## Context and Problem Statement

Sessions clone repositories and add worktrees on the machine, and nobody removes them. How does a station know which ones a session made, when may one go, and how is it certain that nothing is lost and nothing else is touched (https://github.com/Spanwire/spanwire/issues/472)?

## Decision Drivers

- Nothing that exists only in a working copy is ever lost. In doubt it stays, and the station says why.
- The station is where boundaries are enforced (V13): never an action that takes a path.
- It looks for itself instead of asking the agent, whose word proves nothing.
- A station that is stopped at any moment leaves nothing half done for good.

## Considered Options

- The station notes what a session's own tool calls made, checked on disk, and applies fixed rules (chosen).
- It takes every Git folder that is new since the session began: that includes what a person or another session cloned meanwhile.
- It looks for old Git folders below its allowed folders: it can't tell a session's copy from a person's.
- The hub names the folders: a way to delete anything on the machine.

## Decision Outcome

### Which copies are a session's

- The station reads the session's own tool calls (Claude Code's transcripts; what other agents report over ACP) for `git clone`, `gh repo clone` and `git worktree add`. A call only says where to look.
- What it finds is noted when it is a Git working copy (the top of a clone, or a worktree its repository knows) below the allowed folders, reached without a symbolic link, and its Git folder was made while that call ran. A folder that was there before isn't noted, nor is a repository made with `git init`.
- It is noted with its device and inode in `copies.json` in the data folder. Another folder under the same name later isn't it.
- One that another session made too, or works in, is shared from then on and never touched.
- After a `/clear` the copy belongs to the session that goes on.
- Changed by ADR 0063: the folder the station makes for a task's session is noted too. The copies Git made in it since then are that session's, and it goes, as an empty folder, once they went.

### When

- **`workingCopies`** is `keep` (the default) or `clean`, set from Spanwire.
- **Finished** is what Spanwire answers: every snapshot lists the stopped sessions with a copy whose end the station hasn't heard of (`cleanUp.waiting`), and the action `finished` names those that are archived or whose task is done or cancelled. It takes session ids alone; anything beside them is refused. This differs from the issue's design, where Spanwire tells it unasked: asked again with every snapshot, nothing is lost while either side is away.
- With `clean` the copy goes when its session is finished and has been stopped for 2 minutes (a reload stops one for a moment).
- With `keep` the copy stays. If nobody used it for 14 days, neither its session nor Git nor a build, its build output goes, and only that.
- What stays is looked at again every hour.

### What must hold before a whole copy goes

1. It is still the folder that was noted, below the folders allowed now, and holds neither one of them nor a folder of the station's or the agents' own.
2. No session runs in it or shares it, no process works in it (`/proc`, `lsof` on macOS), and Git changed nothing in it after its session ended.
3. No worktree of it is left, and no other noted copy borrows its objects.
4. No Git operation is half done, and a worktree isn't locked.
5. Nothing is uncommitted or untracked, files Git was told not to look at (`assume-unchanged`, `skip-worktree`) included.
6. Every ignored file is known build output.
7. It has no submodules, whose own commits the station doesn't check.
8. No stash.
9. Every local branch and tag is on a remote **now**. The station asks the remote itself, since what a copy remembers of it may be out of date, and fetches what moved on without changing a reference. A commit counts when a branch there contains it or any reference there is it, which covers a merged pull request whose branch is gone. A remote inside another noted copy saves nothing.
10. Nothing is mounted in it.

A check that can't be made is a rule that doesn't hold. For a worktree 8 and 9 ask only for its HEAD: branches and stashes belong to its repository, which stays.

**Build output** is a fixed list in `internal/copies/output.go`: a name together with the file that makes it (`node_modules` beside a `package.json`, `target` beside a `Cargo.toml`), or the file that proves it (`.venv` with a `pyvenv.cfg`). One that holds a Git repository, or an `.env` outside installed packages, isn't. `.DS_Store` counts everywhere.

### Removing

- The copy first gets another name in the same folder. Then the station asks once more whether anything works in it, and rules 4 to 8 and 10; if one no longer holds, the copy gets its name back.
- Everything happens through a handle of the folder it lies in (`os.Root`), and the identity is compared right before. A symbolic link is removed as a link; what it points to is never touched.
- Each step is noted before it is done, so a station that was stopped finishes the removal or takes it back. A restart after an update waits for it (ADR 0047).
- The station's log names every copy and every build output that went or stayed, and why.

### What Spanwire sees

`cleanUp` in the snapshot: `waiting`, `kept` (the folder, a code and a sentence) and `last` (when, what, how much space). It names a copy's folder, as a session's `clones` do, and never a file in it; that is only in the log.

### The owner's limit

`"workingCopies": "off"`, `"keep"` or `"clean"` in the configuration, `clean` when it says nothing; the administrator's file (ADR 0037) replaces it, and one that can't be used means `off`. With `off` nothing is removed or reported, but what sessions make is still noted. There is no flag for it in `station install`, and installing again keeps it. A presence-only or local station does nothing of this.

There is no override per workspace or task: whose copies go is a matter of the machine and its disk.

### Consequences

- Good, because a hub that was taken over can at worst say that a stopped session is finished; the rules still hold.
- Good, because most of the space, `node_modules` and `target`, comes back even with the default.
- Bad, because `keep` is on by default, so an updated station begins to remove build output nobody asked it to.
- Bad, because commits that only the reflog still knows (after a `git reset --hard` or an amend) go with the copy.
- Bad, because some copies are never noted and so stay: made by a script the session ran, by a command that went on in the background after its call, in a `mktemp` folder, by Claude Code's own worktree feature, or cloned again by the station itself for a resume (ADR 0032).
- Bad, because a clone made with `--shared` that the station didn't note isn't known to need its source. Git itself warns of that use.
- Bad, because asking a remote needs its credentials at that moment; without them the copy stays (`remote`).
- Neutral, because two stations with one Claude Code configuration both note a copy. The rename is atomic, so only one removes it.

### Confirmation

`internal/copies` tests every rule with real Git repositories in temporary folders, each with a case that fails without it. `internal/claude`, `internal/driver`, `internal/config`, `internal/actions` and `internal/hub` test what feeds it, and `internal/wire/protocol18_test.go` pins the wire with the hub's fixtures.
