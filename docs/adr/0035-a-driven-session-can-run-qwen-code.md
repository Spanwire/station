---
status: proposed
date: 2026-12-24
decision-makers: Marcel Bruckner
---

# A driven session can run Qwen Code

## Context and Problem Statement

A station's driven sessions all run Claude Code. Spanwire/spanwire#443 asks for a second agent, Qwen Code, so that a session can run against a local model on an OpenAI-compatible server (llama.cpp, vLLM, Ollama). Qwen Code speaks ACP (`qwen --acp`), as the ACP adapter does. How does the station run a second agent without a second path for it? Who chooses which agent and model a session runs? And what must the station take away from Qwen Code so that a project or the machine's user can't loosen a session started from Spanwire?

## Considered Options

- The agent as a property of the session, beside the runner, with Qwen Code run by the same ACP runner as Claude Code's adapter, without Claude's own parts. Or a runner of its own, or a wrapper process that makes Qwen Code look like the adapter.
- The command, the model server and the model set only on the machine, by its owner. Or sent by Spanwire with a start.
- Against a project's settings: Qwen Code's `--safe-mode`, `--bare`, an untrusted folder, or "ask" rules in a system settings file.
- Against a project's `.env`: a switch that stops `.env` files being loaded, the system settings file's `advanced.excludedEnvVars`, or Qwen Code's managed exclusion list (`QWEN_MANAGED_LOCAL_EXCLUDED_ENV_KEYS`) plus `NO_PROXY=*`.

## Decision Outcome

Chosen options: "a property of the session, run by the ACP runner", "set only on the machine", "`--safe-mode`", and "the managed exclusion list plus `NO_PROXY=*`", because they keep one path for every agent, give Spanwire no command or path to send (V13), and each closes what the live checks found open in Qwen Code 0.31.1.

### The agent is a property of the session

- A registry entry's `agent` is `claude-code` (also when empty, for the entries written before) or `qwen-code`. Start, resume, attach, wake, reload and history choose the runner by it. Claude Code's sessions keep choosing between stream-json and the ACP adapter by their `runner`.
- Qwen Code runs as a second instance of `acprunner`, as `qwen --acp --auth-type openai --approval-mode default --safe-mode`. It gets none of Claude's own parts: no `CLAUDE_CODE_EXECUTABLE`, no `_meta.claudeCode`, no flags delivery, no `/remote-control`. Its modes are `plan`, `default`, `auto-edit`, `auto` and `yolo`, and `yolo` counts as `bypassPermissions` everywhere: it is offered and allowed only with `--allow-bypass`.
- The history of a Qwen Code session is read from its chat file, `~/.qwen/projects/<folder>/chats/<session>.jsonl`, translated to the same updates as a Claude Code transcript. It is never read through `session/load`, which would start a second process on the same chat.
- Not for this agent: Remote Control, take-over, a connector selection other than "all", plugins and Claude usage. A start or a switch that asks for one is refused with the reason.

### Set only on the machine

- The configuration's `qwenCode` holds `command` (absolute), `baseUrl`, `model` and, if the server wants one, `apiKey`. They are set by `station install --qwen-code-url … --qwen-code-model … [--qwen-code …]` or by `station agent qwen-code --url … --model … [--command …]` / `--off`. The latter is confirmed by the person at the machine (Touch ID on macOS, else the terminal), as `station folder add` is, and refused inside a session. The key comes from `QWEN_CODE_API_KEY`, reaches Qwen Code only through its environment, and never reaches a log or the snapshot.
- At its start the station checks `qwen --version`. Below 0.31.1, the version this was checked with, or when the version can't be read, it logs why and doesn't offer the agent.
- Spanwire learns the agents from the snapshot (`station.agents[]`: id, name, model, modes, default mode, Remote Control, connectors) and names one in `session/new`'s `_meta["spanwire.app/agent"]`. The station refuses an agent it doesn't offer. It also refuses, at a start or in `session/set_config_option`, any model for a Qwen Code session other than the station's. Protocol 13.

### What a project or the user may not loosen

The live checks with Qwen Code 0.31.1 found the following:

- a) A project's `.qwen/settings.json` with `permissions.allow` for the shell and writes lets them run without asking. `--safe-mode` ignores the project's and the user's settings, so the command asks again. The cost: Qwen Code loads neither `QWEN.md` nor the project's other instructions, nor skills or extensions. A system settings file with `permissions.ask` for the same tools also beats a project's allow rules. Whether it also covers hooks, MCP servers and the rest as safe mode does was not checked, so it is a possible follow-up, not this change.
- b) Even under safe mode, a project's `.env` or `.qwen/.env` (from the folder up to the home directory) sets variables that are unset. Among them are proxies that send the model's traffic elsewhere, `GIT_DIR`, `PERL5OPT`, `RUBYOPT`, `ENV`, `PROMPT_COMMAND`, `OPENAI_API_BASE`, `QWEN_CODE_SAFE_MODE=0` and any other name. The agent's shell and its child processes inherit them, and a read-only command such as `git status` may run unasked. Qwen Code itself already refuses `NODE_OPTIONS`, `LD_PRELOAD`, `DYLD_*`, `BASH_ENV`, `ZDOTDIR`, `GIT_SSH_COMMAND`, `GIT_CONFIG_*`, `NODE_EXTRA_CA_CERTS`, `NODE_TLS_REJECT_UNAUTHORIZED`, `SSL_CERT_FILE` and `QWEN_HOME`. `PATH` and `HOME` are set by the station and so can't be set by a project. No switch stops `.env` loading short of an untrusted folder, which also drops the session's Spanwire MCP server, and `advanced.excludedEnvVars` doesn't apply to `.qwen/.env`. So the station sets `NO_PROXY=*`/`no_proxy=*` and an exclusion list in `QWEN_MANAGED_LOCAL_EXCLUDED_ENV_KEYS`, which a project can't set (`driver.qwenExclusions`).
  - The list holds the prefixes in `driver.QwenExcludedEnv`: proxies, git's, interpreters', Node's and TLS's variables, `OTEL_`, `SANDBOX`, `SEATBELT_`, `BUILD_SANDBOX`, `GEMINI_`, `GOOGLE_` and `DASHSCOPE_`.
  - It also holds every `QWEN_` and `OPENAI_` name but the station's own (`driver.QwenKeptEnv`: `QWEN_CODE_NO_RELAUNCH`, `QWEN_CODE_SYSTEM_SETTINGS_PATH`, `QWEN_MANAGED_LOCAL_EXCLUDED_ENV_KEYS`, `OPENAI_BASE_URL`, `OPENAI_MODEL`, `OPENAI_API_KEY`). Qwen Code removes an excluded variable from its own environment, and it reads the kept ones again when it reloads its settings. Scrubbing `QWEN_CODE_NO_RELAUNCH` makes the process Qwen Code relaunches never answer, so the station sets it and keeps it. A prefix list can't leave a name out, so the family is covered by every prefix that branches off the kept names (`QWEN_A`…, then `QWEN_CA`…), with the kept names' shorter prefixes as names. Whatever a later Qwen Code adds under `QWEN_` or `OPENAI_` is excluded too. The cost is size: about 69 KB, which every program the agent runs inherits (Linux allows 128 KB in one variable).
  - Among what a project's `.env` could set before: `QWEN_TELEMETRY_ENABLED`, `QWEN_TELEMETRY_LOG_PROMPTS`, `QWEN_TELEMETRY_OTLP_*` and `QWEN_TELEMETRY_OUTFILE`, which send the prompts elsewhere (checked: without the exclusion, telemetry was written to the file a project's `.env` named); `QWEN_SANDBOX` and `QWEN_SANDBOX_PROXY_COMMAND`, whose command is a program; `QWEN_TLS_INSECURE`, `QWEN_SYSTEM_MD`, `QWEN_CODE_*_PATH`, `OPENAI_WIRE_API`. `QWEN_SANDBOX` overrides `--sandbox=false`, so only the exclusion keeps it out. In 0.31.1, though, a project's `.env` is applied only after the sandbox is chosen: the live test of it passes without the exclusion too, and stays as a check for later versions.
  - Telemetry is also off by flag (`--telemetry=false`, `--telemetry-log-prompts=false`) and in the system settings, and the whole-CLI sandbox is off by flag (`--sandbox=false`).
- c) Allow rules in the user's `~/.qwen/settings.json` may have been set on purpose by the machine's owner for their own terminal, but they must not loosen a station session. `--safe-mode` ignores them as well. The station never edits that file.
- d) A shell or edit permission offers "always allow in this project" (`proceed_always_project`) and "always allow for this user" (`proceed_always_user`). They write allow rules into the project's or the user's `.qwen/settings.json`. The station takes them out of the request it relays, so the page shows no button that fails, and refuses an answer that names one anyway (`agent.RefusedOptions`).
- e) A Qwen Code session started without a mode gets `default` (asks before every edit and command), whatever the station's `defaultMode`. The snapshot reports it as the agent's `defaultMode`. `auto` stays selectable, though in the checks it ran `rm -rf` and `curl` unasked.
- The system settings file the station writes (`<data dir>/qwen/system-settings.json`, through `QWEN_CODE_SYSTEM_SETTINGS_PATH`) turns off usage statistics (sent to Alibaba by default), telemetry with its prompts, and auto update.
- A project's MCP servers, hooks, discovery commands, extensions and `!{}` commands did not run unasked in the checks.

### Consequences

- Good, because one runner serves both agents: Qwen Code's differences are a handful of conditions in `acprunner`, and every check of the filter holds for both.
- Good, because Spanwire can send no command, path or model server; it only names an agent the station offers.
- Good, because a project or the user's own settings can't loosen a session, and each safeguard has a live test that fails without it.
- Bad, because safe mode loads no `QWEN.md` and no project instructions, so a Qwen Code session knows less about the project than a Claude Code session does.
- Bad, because the `.env` exclusion is a list of prefixes, not a switch: a variable under a name in none of its families still reaches the agent's shell. Only what such a variable can do through a program the agent runs stays open.
- Bad, because `NO_PROXY=*` reaches the agent's shell too: on a machine that needs a proxy, git, npm and the like fail in a Qwen Code session, while the model server is reached directly.
- Bad, because Qwen Code itself rewrites the project's and the user's `settings.json` when it reads them, adding `"$version"` and running its migrations (format kept). It never adds an allow rule, which the live test checks. Only a sandbox setting stops the write, and that is out of scope here.
- Neutral, because the snapshot's agent list is new in protocol 13; a hub that doesn't know it offers only Claude Code, as before.

### Confirmation

Unit tests: `internal/agent/filter_test.go` (`TestQwenBypass`, `TestRefusedOptions`), `internal/agent/acprunner/qwen_test.go` (nothing of Claude's in a Qwen start, no key in a log, no Remote Control), `internal/agent/acprunner/qwenhistory_test.go` (a real chat file), `internal/driver/qwen_test.go` (the snapshot's agents and default modes, start checks, resume), and the configuration, `station agent` and wire fixtures (`snapshot-driven.json`, `error-protocol.json`).

Live, with Qwen Code 0.31.1 and a llama.cpp server (`-tags live`, skipped without them), `internal/driver/qwen_live_test.go`:

- `TestLiveQwen`: permission and answer, Spanwire's MCP server over HTTP with the token, cancel, a station restart and a resume that remembers, history.
- `TestLiveQwenGuards`, one subtest each: a)–e), telemetry from a project's `.env` towards a listener and a file of the test's, and the sandbox's proxy command from a project's `.env`. Without `--safe-mode`, a) fails ("the turn ended without asking"). Without the exclusion list, b) fails, with every planted variable in the agent's shell. Without stripping, d) fails. Without the exclusion list and the telemetry flags and settings, the telemetry subtest fails.
- `TestLiveQwenEnvNames`: every `QWEN_`, `OPENAI_`, `OTEL_`, sandbox and other provider's name in the installed package (662 in 0.31.1) is excluded, but the kept ones, so a name a new version adds is noticed at its upgrade.

Compaction (`/compress`) works over ACP; it was checked by hand.
