package driver

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/claude"
	"github.com/Spanwire/station/station/internal/run"
)

// OpenCode is how OpenCode runs (ADR 0036): its command and the model server it asks, set on the machine only (V13).
type OpenCode struct {
	Command string // opencode, absolute
	BaseURL string // the model server's OpenAI-compatible API
	Model   string // the model's name there
	APIKey  string // only in the agent's environment, never logged
	// AllowCommands are the machine owner's commands that run without asking in the work mode, besides
	// OpenCodeCommands.
	AllowCommands []string
	// Images: the model takes images; otherwise OpenCode is told that it takes text only (ADR 0040).
	Images bool
	// WebSearch names the provider OpenCode searches the web through; empty: the agent searches nowhere, since its
	// words would go to an outside service and the machine's owner turns it on (#160).
	WebSearch string
	// DataDir is the station's folder for OpenCode's configuration, data, state and cache, in place of the person's.
	DataDir string
	// Env is its environment besides OpenCode's own: the sessions' marker and PATH, without CLAUDE_CONFIG_DIR.
	Env []string
	// Context is how many tokens a session may fill, as withContext found it; 0: the model server doesn't say, and
	// OpenCode never compacts on its own.
	Context int
	// task: the session starts in a folder the station made for its task (ADR 0063), so it may set up a repository there
	// without asking; set by startEnv for the one session.
	task bool
}

// OpenCodeMinVersion is the OpenCode its safeguards were checked with (ADR 0036): 2.x reads another configuration
// than 1.x, and an older one is not offered.
const OpenCodeMinVersion = "2.6.7"

// OpenCodeArgs: ACP on stdio. Everything else comes from the environment (openCodeEnv).
var OpenCodeArgs = []string{"acp"}

// OpenCodeProvider is the station's model server's provider id in OpenCode: its model is "<provider>/<model>".
const OpenCodeProvider = "station"

// OpenCodeKeyEnv holds the model server's key in OpenCode's environment; the configuration names it, so the key is
// never in the configuration.
const OpenCodeKeyEnv = "STATION_MODEL_API_KEY"

// OpenCodeCommands are the ordinary commands an OpenCode session in the work mode runs without asking, with any
// arguments (ADR 0036). Tests, linters, formatters and builds run the project's own code: the list keeps ordinary
// work from waiting, it is no boundary against a project.
var OpenCodeCommands = []string{
	"git status", "git diff", "git log", "git show", "git fetch", "git add", "git commit", "git switch", "git checkout -b", "git push",
	"git submodule update", "git merge", "git merge-base", "git config user.name", "git config user.email",
	"gh issue view", "gh issue list", "gh pr view", "gh pr list", "gh pr diff", "gh pr checks", "gh pr status",
	"ls", "pwd", "cat", "head", "tail", "wc", "rg", "which",
	"go test", "go vet", "go build", "gofmt",
	"npm test", "npm run test", "npm run lint", "npm run build", "npm run format", "npm run typecheck", "npm run generate",
	"npx prettier", "npx eslint", "npx vitest",
	"pytest", "python -m pytest", "python3 -m pytest", "uv run pytest", "ruff check", "ruff format",
	"cargo test", "cargo build", "cargo check", "cargo clippy", "cargo fmt",
	"make test", "make lint", "make build", "make check",
	"bin/task start",
}

// openCodeTaskRun is how bin/task runs a command in a task: in the work mode only a command on the list or the
// owner's runs this way without asking.
const openCodeTaskRun = "bin/task run * -- "

// openCodePatterns are commands of the list that need a pattern of their own: a pull request runs without asking
// only as a draft.
var openCodePatterns = []string{"gh pr create *--draft", "gh pr create *--draft *"}

// openCodeSetUp is how a task's session, and no other, sets up the repository it works on in the work mode without
// asking (ADR 0063): a clone of an https address into its folder, and npm ci, alone. Together they run a repository's
// install scripts unasked. gh repo clone isn't one: gh hands git a credential helper of its own on the command line,
// which would reach the repository with the machine's login and not the task's token (ADR 0059).
var openCodeSetUp = []string{"git clone https://*", "npm ci"}

// openCodeAskAfter are the shell patterns that ask in the work mode though a command on the list matches: they come
// after the list, and in OpenCode the last rule that matches wins. A pipe, a redirect, a chain, a substitution, a
// variable or a line break could run something else than the command on the list (OpenCode splits &&, ; and $(…),
// but not a pipe or a redirect); a second "--" could hide another command behind bin/task run. A path that goes up
// (../, ..), starts at the root (/) or at home (~) could reach a file outside the session's folder: OpenCode asks for
// one with its read and edit tools, but not in a command (ADR 0036). ./... (Go's packages) is none of them. A brace
// expansion ({a,b}, {1..3}) asks too: the rules see the text, and the shell then makes options and paths of it that
// none of them saw.
var openCodeAskAfter = []string{
	"*|*", "*>*", "*<*", "*&*", "*;*", "*$*", "*`*", "*\n*", "*\r*", openCodeTaskRun + "* -- *",
	"*{*,*}*", "*{*..*}*",
	"*../*", "* ..", "*/..", "* /*", "*=/*", `*"/*`, "*'/*", "* ~*", "*=~*", `*"~*`, "*'~*",
}

// openCodeCommandAsks ask in the work mode for a command on the list, also behind bin/task run: a pull request that
// isn't a draft; a push that rewrites or deletes what others have, pushes every branch, or names main or master as a
// whole word, HEAD or a refspec with a colon (a push without one fails, see openCodeEnv); an option that runs a
// program of its choice (--upload-pack, --receive-pack, --exec, rg's --pre) or writes a file anywhere (--output); an
// option after git config user.name or user.email — a dash that starts a word after a space, a tab, a quote, a
// backslash, a brace or a comma, so a quoted, tabbed, escaped or brace-written option asks too — since git takes
// options after the value, and --global, --file, -f or --unset would change the person's own configuration or a
// file of their choice (#216); a quote in git push or git fetch, which would hide main or an option from these
// rules; and anything in git clone but its one address (ADR 0063).
// main and master ask only as a whole word: a branch such as maintenance, fix-mainline or masterplan does not hold
// one whole. A word is whole when a space, a tab, a slash or a quote comes before it and it ends the command or is
// followed by a space, a tab, a quote, ~ or ^.
var openCodeCommandAsks = func() []string {
	asks := []string{
		"gh pr create *--draft=*",
		"git push *-f", "git push *-f *", "git push *--force*", "git push *+*", "git push *--mirror*", "git push *--delete*", "git push *-d *",
		"git push *--all*", "git push *:*", `git push *"*`, "git push *'*", `git fetch *"*`, "git fetch *'*",
		// A clone takes its address and nothing else: whatever follows it could be an option (-c and --template set hooks,
		// --upload-pack runs a program, --separate-git-dir and --reference reach another folder) or a target outside the
		// folder, and no rule can tell what the shell makes of it. "?*" is at least one character: a pattern ending in " *"
		// would match the address alone. In the address, quotes, braces, brackets and a segment starting with a dot (also
		// an escaped one, as OpenCode reads a backslash as a slash) ask.
		"git clone https:* ?*", "git clone https:*\t*", `git clone https:*"*`, "git clone https:*'*", "git clone https:*{*",
		"git clone https:*[*", "git clone https:*/.*",
	}
	for _, word := range []string{"main", "master"} {
		for _, before := range []string{" ", "\t", "/", "\"", "'"} {
			for _, after := range []string{"", " *", "\t*", "\"*", "'*", "~*", "^*"} {
				asks = append(asks, "git push *"+before+word+after)
			}
		}
	}
	// An option after the name or the email asks when a dash starts a word: right after the key, whose space comes
	// before it, and after any space, tab, double quote, single quote, backslash, brace or comma, so an escaped or
	// brace-written option asks too. A hyphen inside a word does not ask.
	for _, before := range []string{" ", "\t", "\"", "'", "\\", "{", ","} {
		for _, key := range []string{"user.name", "user.email"} {
			if before == " " {
				asks = append(asks, "git config "+key+" -*")
			}
			asks = append(asks, "git config "+key+" *"+before+"-*")
		}
	}
	return append(asks,
		"git push *HEAD*", "git push *@*",
		"git push *--receive-pack*", "git push *--exec*", "git fetch *--upload-pack*", "git fetch *-u *", "rg *--pre*", "* --output*",
	)
}()

// openCodeRule is one of OpenCode's permission rules.
type openCodeRule struct {
	Action   string `json:"action"`
	Resource string `json:"resource"`
	Effect   string `json:"effect"`
}

func rule(action, resource, effect string) openCodeRule {
	return openCodeRule{Action: action, Resource: resource, Effect: effect}
}

// openCodeConfig is the configuration the station gives OpenCode, in OPENCODE_CONFIG_CONTENT; a project's is off and
// the person's is not read (openCodeEnv). The model server is the station's only provider. Every agent of OpenCode's
// own is hidden, so no subagent runs on rules of its own; the station's modes are agents of its own. For all: what
// isn't allowed asks, reading runs, Code Mode is off (execute denied: its script could reach OpenCode's own tools,
// and MCP tools are listed directly), and Spanwire's tools run without asking.
func openCodeConfig(o OpenCode) map[string]any {
	// Without capabilities OpenCode takes a model for one that takes images; with text only it puts an error text in
	// an image's place in every request, so one image doesn't end the session (#155).
	input := []string{"text"}
	if o.Images {
		input = append(input, "image")
	}
	model := map[string]any{"name": o.Model, "capabilities": map[string][]string{"input": input, "output": {"text"}}}
	if o.Context > 0 {
		model["limit"] = map[string]int{"context": o.Context, "output": min(openCodeOutput, o.Context/4)}
	}
	base := []openCodeRule{rule("*", "*", "ask"), rule("read", "*", "allow"), rule("glob", "*", "allow"), rule("grep", "*", "allow"),
		rule("execute", "*", "deny"), rule("subagent", "*", "deny"), rule(MCPToolsAction, "*", "allow")}
	edit := []openCodeRule{rule("edit", "*", "allow")}
	work := append([]openCodeRule{}, edit...)
	for _, c := range append(append([]string{}, OpenCodeCommands...), o.AllowCommands...) {
		work = append(work, rule("shell", c, "allow"), rule("shell", c+" *", "allow"))
		if !strings.HasPrefix(c, "bin/task ") {
			work = append(work, rule("shell", openCodeTaskRun+c, "allow"), rule("shell", openCodeTaskRun+c+" *", "allow"))
		}
	}
	patterns := openCodePatterns
	if o.task {
		patterns = append(append([]string{}, patterns...), openCodeSetUp...)
	}
	for _, p := range patterns {
		work = append(work, rule("shell", p, "allow"), rule("shell", openCodeTaskRun+p, "allow"))
	}
	for _, p := range openCodeCommandAsks {
		work = append(work, rule("shell", p, "ask"), rule("shell", openCodeTaskRun+p, "ask"))
	}
	for _, p := range openCodeAskAfter {
		work = append(work, rule("shell", p, "ask"))
	}
	yolo := []openCodeRule{rule("*", "*", "allow"), rule("execute", "*", "deny"), rule("subagent", "*", "deny")}
	agents := map[string]any{}
	for _, hidden := range []string{"build", "plan", "general", "explore"} {
		agents[hidden] = map[string]any{"hidden": true}
	}
	agents["title"] = map[string]any{"disabled": true} // its request outlives a cancel and holds the model (#108)
	modes := map[string][]openCodeRule{
		"ask":                    {},
		"edit":                   edit,
		"work":                   work,
		agent.OpenCodeBypassMode: yolo,
	}
	for mode, rules := range modes {
		agents[mode] = map[string]any{"mode": "primary", "description": agent.ModeName(mode), "permissions": rules}
	}
	return map[string]any{
		"providers": map[string]any{OpenCodeProvider: map[string]any{
			"name": "Station", "package": "@opencode/ai/providers/openai-compatible",
			"settings": map[string]any{"baseURL": o.BaseURL, "apiKey": "{env:" + OpenCodeKeyEnv + "}"},
			"models":   map[string]any{o.Model: model},
		}},
		"model":         OpenCodeModel(o.Model),
		"share":         "disabled",
		"update":        "disable",
		"permissions":   base,
		"instructions":  []string{o.howToPath()}, // added to OpenCode's own prompt; an agent's "system" would replace it
		"websearch":     webSearchSetting(o.WebSearch),
		"default_agent": agent.KindOf(agent.OpenCode).DefaultMode,
		"agents":        agents,
	}
}

// webSearchSetting is OpenCode's websearch setting: false while the machine's owner hasn't named a provider, and then
// that provider's. Off, the agent searches the web nowhere, since its words would go to an outside service (#160).
func webSearchSetting(provider string) any {
	if provider == "" {
		return false
	}
	return map[string]any{"provider": provider}
}

// MCPToolsAction is OpenCode's permission action of Spanwire's MCP server's tools (<server>_<tool>).
const MCPToolsAction = "spanwire_*"

// OpenCodeModel is the model as OpenCode names it: the station's provider and the model server's name.
func OpenCodeModel(model string) string { return OpenCodeProvider + "/" + model }

// openCodeEnv is OpenCode's environment on top of the station's: its configuration; a project's configuration off
// (opencode.json, .opencode/ with its plugins, agents and commands, AGENTS.md); the person's configuration, data and
// Claude Code's files not read, since their rules and "always allow" answers would hold; OpenCode's free cloud
// models, updates and the models.dev fetch off; git's push.default nothing; and the model server's key.
func openCodeEnv(o OpenCode) []string {
	cfg, _ := json.Marshal(openCodeConfig(o)) // strings, lists and maps of them only
	key := o.APIKey
	if key == "" {
		key = "none" // the openai-compatible provider wants one; a server without keys ignores it
	}
	dir := filepath.Join(o.DataDir, "opencode")
	return append(append([]string{}, o.Env...),
		"OPENCODE_CONFIG_CONTENT="+string(cfg),
		"OPENCODE_DISABLE_PROJECT_CONFIG=1",
		"OPENCODE_DISABLE_CLAUDE_CODE=1",
		"OPENCODE_CONFIG_DIR="+filepath.Join(dir, "config"),
		"XDG_DATA_HOME="+filepath.Join(dir, "data"),
		"XDG_STATE_HOME="+filepath.Join(dir, "state"),
		"XDG_CACHE_HOME="+filepath.Join(dir, "cache"),
		"OPENCODE_DISABLE_AUTOUPDATE=1",
		"OPENCODE_DISABLE_MODELS_FETCH=1",
		"OPENCODE_DISABLE_FREE_MODELS=1",
		// a push names what it pushes, so the rules see it: without a refspec it fails instead of pushing the current
		// branch, main perhaps
		"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=push.default", "GIT_CONFIG_VALUE_0=nothing",
		OpenCodeKeyEnv+"="+key,
	)
}

// openCodeVersion finds the version in `opencode --version` ("opencode v2.6.7").
var openCodeVersion = regexp.MustCompile(`\bv?(\d+)\.(\d+)\.(\d+)\b`)

// CheckOpenCode runs `opencode --version` and refuses one older than OpenCodeMinVersion, or one whose version it
// can't read.
func CheckOpenCode(ctx context.Context, r run.Runner, o OpenCode) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	out, err := r.Run(ctx, run.Cmd{Name: o.Command, Args: []string{"--version"}, Env: o.Env})
	if err != nil {
		return fmt.Errorf("%s --version: %w", o.Command, err)
	}
	m := openCodeVersion.FindStringSubmatch(string(out))
	if m == nil {
		return fmt.Errorf("%s --version: no version in %q", o.Command, string(out))
	}
	var have, minimum [3]int
	for i := range have {
		have[i], _ = strconv.Atoi(m[i+1])
	}
	for i, p := range openCodeVersion.FindStringSubmatch(OpenCodeMinVersion)[1:] {
		minimum[i], _ = strconv.Atoi(p)
	}
	if have[0] != minimum[0] || claude.OlderThan(have, minimum) {
		return fmt.Errorf("OpenCode %d.%d.%d is not %d.x from %s, the version this station's safeguards were checked with; install that one (the release archive from github.com/anomalyco/opencode)",
			have[0], have[1], have[2], minimum[0], OpenCodeMinVersion)
	}
	return nil
}
