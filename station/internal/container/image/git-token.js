#!/usr/local/bin/node
// Git's credential helper in a session's container, and how the station hands it a task's repository token (ADR 0065).
//
//	git-token set      the station: a token as JSON on stdin, in place of the task's earlier one
//	git-token forget   the station: {"task": "…"} on stdin
//	git-token get      git: the token of the repository it asks for, or nothing
//
// The tokens are in memory only (a tmpfs) and end with the container.
"use strict";
const crypto = require("node:crypto");
const fs = require("node:fs");
const path = require("node:path");

const dir = "/run/spanwire/git";
const file = (task) => path.join(dir, crypto.createHash("sha256").update(task).digest("hex") + ".json");
const repository = (host, p) => host.toLowerCase() + "/" + p.replace(/^\/+|\/+$/g, "").replace(/\.git$/, "").toLowerCase();

const actions = {
  set(input) {
    const token = JSON.parse(input);
    fs.mkdirSync(dir, { recursive: true, mode: 0o700 });
    const tmp = file(token.task) + "." + process.pid;
    fs.writeFileSync(tmp, input, { mode: 0o600 });
    fs.renameSync(tmp, file(token.task)); // git reads the old one or the new one, never half of one
  },
  forget(input) {
    fs.rmSync(file(JSON.parse(input).task), { force: true });
  },
  get(input) {
    const asked = Object.fromEntries(input.split("\n").filter((l) => l.includes("=")).map((l) => [l.slice(0, l.indexOf("=")), l.slice(l.indexOf("=") + 1)]));
    if (asked.protocol !== "https" || !asked.host || !asked.path || !fs.existsSync(dir)) return;
    for (const name of fs.readdirSync(dir).filter((n) => n.endsWith(".json"))) {
      const token = JSON.parse(fs.readFileSync(path.join(dir, name), "utf8"));
      if (repository(token.host, token.path) === repository(asked.host, asked.path) && Date.parse(token.expiresAt) > Date.now()) {
        process.stdout.write(`username=${token.username}\npassword=${token.secret}\n`);
        return;
      }
    }
  },
};

const action = actions[process.argv[2]];
if (action) action(fs.readFileSync(0, "utf8")); // git's store and erase: nothing to do
