#!/usr/bin/env node
// Prepares a new session's volume from the JSON on stdin (ADR 0065): the person's name and address for its commits, and
// its own clone of origin, on branch when the remote still has it.
"use strict";
const { execFileSync } = require("node:child_process");
const fs = require("node:fs");

const { origin, branch, name, email } = JSON.parse(fs.readFileSync(0, "utf8"));
const env = { ...process.env, GIT_TERMINAL_PROMPT: "0", LC_ALL: "C" };
const git = (...args) => execFileSync("git", args, { stdio: ["ignore", "pipe", "pipe"], encoding: "utf8", env });

try {
  if (name) git("config", "--global", "user.name", name);
  if (email) git("config", "--global", "user.email", email);
  if (origin) {
    const there = branch && git("ls-remote", "--heads", "--", origin, `refs/heads/${branch}`) !== "";
    git("clone", ...(there ? ["--branch", branch] : []), "--", origin, "/session/project");
  }
} catch (e) {
  process.stderr.write(e.stderr || String(e));
  process.exit(1);
}
