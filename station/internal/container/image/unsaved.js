#!/usr/local/bin/node
// Says what would be lost with a session's volume, as JSON: files no commit holds, commits no remote has, stashes, and
// what they are, as a digest that changes with them (ADR 0065). It runs in a container of its own, without a network and
// without a login, since the repositories are the session's and Git runs what their configuration names.
"use strict";
const crypto = require("node:crypto");
const { execFileSync } = require("node:child_process");
const fs = require("node:fs");
const path = require("node:path");

const digest = crypto.createHash("sha256");
const found = { dirty: 0, unpushed: 0, stashes: 0, repositories: [] };
const seen = new Set(); // repositories whose commits were counted, once for all their worktrees

const git = (dir, ...args) => gitWith("", dir, ...args);
function gitWith(input, dir, ...args) {
  return execFileSync("git", ["-C", dir, "-c", "core.fsmonitor=false", "-c", "core.hooksPath=/dev/null", ...args], {
    encoding: "utf8",
    maxBuffer: 256 << 20,
    input,
    env: { ...process.env, GIT_OPTIONAL_LOCKS: "0", GIT_TERMINAL_PROMPT: "0", LC_ALL: "C" },
  });
}
const lines = (s) => s.split("\n").filter(Boolean);

function stamp(file) {
  const s = fs.lstatSync(file, { throwIfNoEntry: false });
  digest.update(`${file}\0${s ? `${s.size} ${s.mtimeMs}` : "gone"}\n`);
}

function repository(dir) {
  const changed = git(dir, "status", "--porcelain=v1", "-z", "--no-renames", "--untracked-files=all", "--ignore-submodules=none").split("\0").filter(Boolean);
  for (const c of changed) {
    digest.update(c.slice(0, 3));
    stamp(path.join(dir, c.slice(3)));
  }
  let unpushed = 0;
  let stashes = 0;
  const common = fs.realpathSync(path.resolve(dir, git(dir, "rev-parse", "--git-common-dir").trim()));
  if (!seen.has(common)) {
    seen.add(common);
    const heads = lines(git(dir, "worktree", "list", "--porcelain")).filter((l) => /^HEAD [0-9a-f]*[1-9a-f]/.test(l)).map((l) => l.slice(5));
    const known = path.join(common, "spanwire-cloned"); // the tags the clone brought
    const cloned = fs.existsSync(known) ? lines(fs.readFileSync(known, "utf8")).filter((l) => /^[0-9a-f]{40,64}$/.test(l)) : [];
    const commits = lines(gitWith(cloned.map((c) => `^${c}\n`).join(""), dir, "rev-list", "--ignore-missing", "--stdin", ...heads, "--branches", "--tags", "--not", "--remotes"));
    const stash = lines(git(dir, "stash", "list", "--format=%H"));
    digest.update([...commits, "", ...stash].join("\n"));
    unpushed = commits.length;
    stashes = stash.length;
  }
  found.dirty += changed.length;
  found.unpushed += unpushed;
  found.stashes += stashes;
  if (changed.length || unpushed || stashes) found.repositories.push(path.basename(dir));
}

// walk looks for repositories below dir; loose: a file outside every repository is work too.
function walk(dir, loose) {
  if (fs.existsSync(path.join(dir, ".git"))) return repository(dir);
  for (const e of fs.readdirSync(dir, { withFileTypes: true })) {
    const p = path.join(dir, e.name);
    if (e.isDirectory()) {
      if (e.name !== "node_modules") walk(p, loose);
    } else if (loose) {
      found.dirty++;
      stamp(p);
    }
  }
}

walk("/session/project", true);
walk("/session/tmp", false);
walk("/session/home", false);
process.stdout.write(JSON.stringify({ ...found, digest: digest.digest("hex") }));
