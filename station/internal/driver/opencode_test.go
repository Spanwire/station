package driver

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/Spanwire/station/station/internal/acp"
	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/agent/acprunner"
	"github.com/Spanwire/station/station/internal/agent/fakeagent"
	"github.com/Spanwire/station/station/internal/wire"
)

// withOpenCode adds OpenCode's runner, the fake logging to log, to a fixture's driver, as Agents builds it.
func withOpenCode(log string) func(*Options) {
	return func(o *Options) {
		exe, _ := os.Executable()
		o.Agents[agent.OpenCode] = acprunner.New(acprunner.Config{Tool: agent.OpenCode, Command: []string{exe}, Roots: o.Roots, LiveRoots: o.LiveRoots,
			AllowBypass: o.AllowBypass, Env: []string{fakeagent.EnvRun + "=1", fakeagent.EnvLog + "=" + log}, ModeOption: "mode", Modes: agent.OpenCodeModes}, o.Spawner)
		o.Models = map[string]string{agent.OpenCode: OpenCodeModel("qwen4-35b-a3b")}
	}
}

func openCodeStart(mode string) wire.StartArgs {
	return wire.StartArgs{Name: "local-1", DrivenStart: &wire.DrivenStart{Driven: true, Mode: mode, Tool: agent.OpenCode}}
}

// An OpenCode session (ADR 0036) starts in work, its mode set and switched through OpenCode's mode config option,
// never session/set_mode; the station offers it with its model and modes, yolo only where bypass is allowed, and
// refuses another model.
func TestOpenCodeSession(t *testing.T) {
	olog := filepath.Join(t.TempDir(), "opencode.jsonl")
	f := setup(t, fakeagent.Script{}, false, withOpenCode(olog))
	ctx := context.Background()
	r, err := f.d.Start(ctx, openCodeStart(""))
	if err != nil {
		t.Fatal(err)
	}
	if s := f.session(t, r.SessionID); s.Agent != agent.OpenCode || s.Mode != "work" {
		t.Fatalf("session %+v", s.Driven)
	}
	st := f.d.Station()
	var oc *wire.DrivenAgent
	for i := range st.Agents {
		if st.Agents[i].ID == agent.OpenCode {
			oc = &st.Agents[i]
		}
	}
	if oc == nil || oc.Name != "OpenCode" || oc.Model == nil || *oc.Model != "station/qwen4-35b-a3b" || oc.DefaultMode != "work" || oc.RemoteControl || oc.Connectors {
		t.Fatalf("agents %+v", st.Agents)
	}
	var ids []string
	for _, m := range oc.Modes {
		ids = append(ids, m.ID)
	}
	if !slices.Equal(ids, []string{"ask", "edit", "work"}) {
		t.Fatalf("modes %v", ids)
	}
	send := func(id, method string, params any) error {
		m, _ := acp.NewRequest(json.RawMessage(`"m-`+method+`"`), method, params)
		raw, _ := m.Marshal()
		return f.d.Send(ctx, id, raw)
	}
	if err := send(r.SessionID, agent.MethodSetMode, map[string]string{"sessionId": r.SessionID, "modeId": "yolo"}); !errors.Is(err, agent.ErrRefused) {
		t.Fatalf("set_mode yolo: %v", err)
	}
	if err := send(r.SessionID, agent.MethodSetMode, map[string]string{"sessionId": r.SessionID, "modeId": "ask"}); err != nil {
		t.Fatal(err)
	}
	if err := send(r.SessionID, agent.MethodSetConfigOption, map[string]string{"sessionId": r.SessionID, "configId": "model", "value": "ollama/qwen4:35b-a3b"}); !errors.Is(err, agent.ErrRefused) {
		t.Fatalf("another model: %v", err)
	}
	waitFor(t, "the mode ask at OpenCode", func() bool {
		data, _ := os.ReadFile(olog)
		return strings.Contains(string(data), `"value":"ask"`)
	})
	data, _ := os.ReadFile(olog)
	if strings.Contains(string(data), `"session/set_mode"`) || !strings.Contains(string(data), `"configId":"mode","sessionId":"`+r.SessionID+`","value":"work"`) {
		t.Fatalf("OpenCode got %s", data)
	}
	other := openCodeStart("work")
	other.Model = wire.Str("ollama/qwen4:35b-a3b")
	if _, err := f.d.Start(ctx, other); !errors.Is(err, agent.ErrRefused) {
		t.Fatalf("a start with another model: %v", err)
	}
	if _, err := f.d.Start(ctx, openCodeStart("yolo")); !errors.Is(err, agent.ErrRefused) {
		t.Fatalf("a start in yolo: %v", err)
	}
	bypass := setup(t, fakeagent.Script{}, true, withOpenCode(filepath.Join(t.TempDir(), "opencode.jsonl")))
	if _, err := bypass.d.Start(ctx, openCodeStart("yolo")); err != nil {
		t.Fatalf("yolo with bypass allowed: %v", err)
	}
}

// openCodeMatch is OpenCode 2.6.7's wildcard on a whole value (packages/core/src/util/wildcard.ts): * any characters,
// ? one, the rest itself; a backslash is read as a slash in both, and a pattern's trailing " *" may be left out.
func openCodeMatch(pattern, value string) bool {
	pattern, value = strings.ReplaceAll(pattern, `\`, "/"), strings.ReplaceAll(value, `\`, "/")
	head, optional := strings.CutSuffix(pattern, " *")
	var b strings.Builder
	b.WriteString(`^`)
	for _, r := range head {
		switch r {
		case '*':
			b.WriteString(`[\s\S]*`)
		case '?':
			b.WriteString(`[\s\S]`)
		default:
			b.WriteString(regexp.QuoteMeta(string(r)))
		}
	}
	if optional {
		b.WriteString(`( [\s\S]*)?`)
	}
	b.WriteString(`$`)
	return regexp.MustCompile(b.String()).MatchString(value)
}

// effect is what OpenCode decides for action on resource in agent mode: the top-level rules, then the agent's, the
// last that matches winning.
func effect(t *testing.T, cfg map[string]any, mode, action, resource string) string {
	t.Helper()
	rules := append([]openCodeRule{}, cfg["permissions"].([]openCodeRule)...)
	rules = append(rules, cfg["agents"].(map[string]any)[mode].(map[string]any)["permissions"].([]openCodeRule)...)
	out := ""
	for _, r := range rules {
		if openCodeMatch(r.Action, action) && openCodeMatch(r.Resource, resource) {
			out = r.Effect
		}
	}
	return out
}

// OpenCode is told what the model takes: text only, unless the setting says images too (#155).
func TestOpenCodeCapabilities(t *testing.T) {
	for images, want := range map[bool]string{
		false: `"capabilities":{"input":["text"],"output":["text"]}`,
		true:  `"capabilities":{"input":["text","image"],"output":["text"]}`,
	} {
		o := OpenCode{Model: "m", Images: images}
		if cfg, _ := json.Marshal(openCodeConfig(o)); !strings.Contains(string(cfg), want) {
			t.Errorf("images %v: want %s in %s", images, want, cfg)
		}
		agents, _, _ := Agents(RunnerConfig{OpenCode: &o}, nil)
		if agent.IsTextOnly(agents[agent.OpenCode]) == images {
			t.Errorf("images %v: the runner says the opposite", images)
		}
	}
}

// OpenCode is told about web search (#160): off unless the setting names a provider, and then that provider's.
func TestOpenCodeWebSearch(t *testing.T) {
	for search, want := range map[string]string{
		"":      `"websearch":false`,
		"exa":   `"websearch":{"provider":"exa"}`,
		"brave": `"websearch":{"provider":"brave"}`,
	} {
		cfg, _ := json.Marshal(openCodeConfig(OpenCode{Model: "m", WebSearch: search}))
		if !strings.Contains(string(cfg), want) {
			t.Errorf("web search %q: want %s in %s", search, want, cfg)
		}
	}
}

// OpenCode asks the model for no session title, since the station names sessions itself (#108).
func TestOpenCodeNoTitle(t *testing.T) {
	cfg, _ := json.Marshal(openCodeConfig(OpenCode{Model: "m"}))
	if !strings.Contains(string(cfg), `"title":{"disabled":true}`) {
		t.Errorf("want %s in %s", `"title":{"disabled":true}`, cfg)
	}
}

// The modes' rules (ADR 0036): ask asks for all but reading; edit lets edits run; work runs the list and the owner's
// commands, and asks for anything chained, piped, redirected or substituted, a push to main or master as a whole word, a path outside the
// folder, and a command behind bin/task run that isn't on the list; yolo runs every
// command; in every mode Code Mode is off, subagents are off, and Spanwire's tools run without asking.
func TestOpenCodeRules(t *testing.T) {
	cfg := openCodeConfig(OpenCode{BaseURL: "http://127.0.0.1:8090/v1", Model: "m", AllowCommands: []string{"make deploy-preview"}, task: true})
	for _, mode := range agent.OpenCodeModes {
		for action, want := range map[string]string{"execute": "deny", "subagent": "deny", "spanwire_complete_task": "allow", "read": "allow"} {
			if got := effect(t, cfg, mode, action, "x"); got != want {
				t.Errorf("%s: %s is %s", mode, action, got)
			}
		}
	}
	for _, c := range []struct{ mode, action, resource, want string }{
		{"ask", "edit", "a.go", "ask"},
		{"ask", "shell", "git status", "ask"},
		{"ask", "webfetch", "https://example.com", "ask"},
		{"edit", "edit", "a.go", "allow"},
		{"edit", "shell", "git status", "ask"},
		{"work", "edit", "a.go", "allow"},
		{"work", "webfetch", "https://example.com", "ask"},
		{"ask", "external_directory", "/etc/*", "ask"},
		{"edit", "external_directory", "/etc/*", "ask"},
		{"work", "external_directory", "/etc/*", "ask"},
		{"ask", "shell", "cat ../x", "ask"},
		{"edit", "shell", "cat /etc/passwd", "ask"},
		{"work", "shell", "git status", "allow"},
		{"work", "shell", "git status --short", "allow"},
		{"work", "shell", "git commit -m 'Fix add'", "allow"},
		{"work", "shell", "git push -u origin spanwire-1", "allow"},
		{"work", "shell", "git push -u origin spanwire-108-domain-knows-no-door", "allow"},
		{"work", "shell", "git push origin maintenance", "allow"},
		{"work", "shell", "git push origin fix-mainline", "allow"},
		{"work", "shell", "git push origin masterplan", "allow"},
		{"work", "shell", "bin/task run x -- git push -u origin spanwire-108-domain-knows-no-door", "allow"},
		{"work", "shell", "gh pr create --draft --title x", "allow"},
		{"work", "shell", "gh pr create --title x --draft", "allow"},
		{"work", "shell", "gh pr create --title x", "ask"},
		{"work", "shell", "gh pr create --draft=false --title x", "ask"},
		{"work", "shell", "gh pr merge 3", "ask"},
		{"work", "shell", "gh pr view 3", "allow"},
		{"work", "shell", "go test ./...", "allow"},
		{"work", "shell", "make deploy-preview", "allow"},
		{"work", "shell", "make deploy", "ask"},
		{"work", "shell", "git push --force origin main", "ask"},
		{"work", "shell", "git push -f", "ask"},
		{"work", "shell", "git push origin +main", "ask"},
		{"work", "shell", "git push origin main", "ask"},
		{"work", "shell", "git push origin master", "ask"},
		{"work", "shell", "git push origin \"main\"", "ask"},
		{"work", "shell", "git push origin 'master'", "ask"},
		{"work", "shell", "git push origin refs/heads/master", "ask"},
		{"work", "shell", "git push origin main --tags", "ask"},
		{"work", "shell", "git push origin \"refs/heads/main\"", "ask"},
		{"work", "shell", "git push origin\tmain", "ask"},
		{"work", "shell", "bin/task run x -- git push origin master", "ask"},
		{"work", "shell", "git push origin HEAD:main", "ask"},
		{"work", "shell", "git push origin HEAD", "ask"},
		{"work", "shell", "git push origin @", "ask"},
		{"work", "shell", "git push origin x:y", "ask"},
		{"work", "shell", "git push origin main spanwire-1", "ask"},
		{"work", "shell", "git push -u origin refs/heads/main", "ask"},
		{"work", "shell", "git push --all origin", "ask"},
		{"work", "shell", "git push --receive-pack=x origin spanwire-1", "ask"},
		{"work", "shell", "git fetch --upload-pack=x origin", "ask"},
		{"work", "shell", "git fetch -u x origin", "ask"},
		{"work", "shell", "git fetch origin", "allow"},
		{"work", "shell", "git submodule update --init --recursive", "allow"},
		{"work", "shell", "git merge origin/main", "allow"},
		{"work", "shell", "git merge-base origin/main HEAD", "allow"},
		{"work", "shell", `git config user.name "Some One"`, "allow"},
		{"work", "shell", "git config user.email a@example.com", "allow"},
		{"work", "shell", "git config user.name", "allow"},
		{"work", "shell", "npm run generate", "allow"},
		{"work", "shell", "npx prettier --write a.ts", "allow"},
		{"work", "shell", "npx eslint a.ts", "allow"},
		{"work", "shell", "npx vitest run a.test.ts", "allow"},
		{"work", "shell", "git clone https://github.com/a/b", "allow"},
		{"work", "shell", "git clone https://github.com/a/my-repo.git", "allow"},
		{"work", "shell", "git clone https://github.com/a/b b-copy", "ask"},
		{"work", "shell", "bin/task run x -- git clone https://github.com/a/b", "allow"},
		{"work", "shell", "npm ci", "allow"},
		{"work", "shell", "bin/task run x -- npm ci", "allow"},
		{"work", "shell", "npm ci --foreground-scripts", "ask"},
		{"work", "shell", "npm ci && touch x", "ask"},
		{"work", "shell", "npm install", "ask"},
		{"work", "shell", "npm install left-pad", "ask"},
		{"work", "shell", "gh repo clone a/b", "ask"},
		{"work", "shell", "git clone git@github.com:a/b.git", "ask"},
		{"work", "shell", "git clone file:///home/you/secret", "ask"},
		{"work", "shell", "git clone ext::sh -c touch% x", "ask"},
		{"work", "shell", "git clone http://github.com/a/b", "ask"},
		{"work", "shell", "git clone --depth 1 https://github.com/a/b", "ask"},
		{"work", "shell", "git clone https://github.com/a/b -c core.hooksPath=h", "ask"},
		{"work", "shell", "git clone https://github.com/a/b --template=t", "ask"},
		{"work", "shell", "git clone https://github.com/a/b --upload-pack=x", "ask"},
		{"work", "shell", "git clone https://github.com/a/b\t--config=x", "ask"},
		{"work", "shell", `git clone https://github.com/a/b "--separate-git-dir=x"`, "ask"},
		{"work", "shell", "git clone https://github.com/a/b '-c' x", "ask"},
		{"work", "shell", `git clone https://github.com/a/b \-c x`, "ask"},
		{"work", "shell", "git clone https://github.com/a/b {-c,x}", "ask"},
		{"work", "shell", "git clone https://github.com/a/b ../b", "ask"},
		{"work", "shell", "git clone https://github.com/a/b /tmp/b", "ask"},
		{"work", "shell", "git clone https://github.com/a/b ~/b", "ask"},
		{"work", "shell", "git clone https://github.com/a/b ..", "ask"},
		{"work", "shell", "bin/task run x -- git clone https://github.com/a/b -c x=y", "ask"},
		// The shell expands what the rules match as text: braces write options and other targets.
		{"work", "shell", "git clone https://github.com/a/b {b,}-ccore.hooksPath=h", "ask"},
		{"work", "shell", "git clone https://github.com/a/b {/tmp/x,}", "ask"},
		{"work", "shell", "git clone https://github.com/a/b {~/.config/git,}", "ask"},
		{"work", "shell", `git clone https://github.com/a/b .""./x`, "ask"},
		{"work", "shell", `git clone https://github.com/a/b .''./x`, "ask"},
		{"work", "shell", `git clone https://github.com/a/b .\./x`, "ask"},
		{"work", "shell", "git clone https://github.com/a/b .?", "ask"},
		{"work", "shell", "git clone https://github.com/a/b .*", "ask"},
		{"work", "shell", "git clone https://github.com/a/b *", "ask"},
		{"work", "shell", "git clone https://github.com/a/b x", "ask"},
		{"work", "shell", "git clone https://github.com/a/b\tx", "ask"},
		{"work", "shell", "git clone https://github.com/a/b{,}", "ask"},
		{"work", "shell", "git clone https://github.com/a/{b,c}", "ask"},
		{"work", "shell", "git clone https://github.com/{1..2}", "ask"},
		{"work", "shell", "git clone https://github.com/a/b[x]", "ask"},
		{"work", "shell", `git clone https://github.com/a/b""`, "ask"},
		{"work", "shell", `git clone https://github.com/a/b''`, "ask"},
		{"work", "shell", `git clone https://github.com/a/b\ x`, "ask"},
		{"work", "shell", "git clone https://github.com/a/.?/x", "ask"},
		{"work", "shell", "git clone https://github.com/a/.*", "ask"},
		{"work", "shell", `git clone https://github.com/a/\.\./x`, "ask"},
		{"work", "shell", "bin/task run x -- git clone https://github.com/a/b {b,}-ccore.hooksPath=h", "ask"},
		{"work", "shell", "bin/task run x -- git clone https://github.com/a/b {/tmp/x,}", "ask"},
		{"work", "shell", "bin/task run x -- git clone https://github.com/a/b x", "ask"},
		{"work", "shell", "git config user.name x {y,}--global", "ask"},
		{"work", "shell", "git config user.email x {,}--global", "ask"},
		{"work", "shell", "git config user.name x{,} {y,}-f z", "ask"},
		{"work", "shell", "bin/task run x -- git config user.name x {y,}--global", "ask"},
		{"work", "shell", "cat {a,/etc/passwd}", "ask"},
		{"work", "shell", "cat .{.,}/x", "ask"},
		{"work", "shell", "ls {1..3}", "ask"},
		{"work", "shell", "git log {--oneline,--all}", "ask"},
		{"work", "shell", "rg x {a,}--pre=sh", "ask"},
		{"work", "shell", "git diff {a,}--output=x", "ask"},
		{"work", "shell", "git push origin x{a,b}", "ask"},
		{"work", "shell", `git push origin ma""in`, "ask"},
		{"work", "shell", "git push origin ma''in", "ask"},
		{"work", "shell", `git fetch --upload""-pack=x origin`, "ask"},
		{"work", "shell", `bin/task run x -- git push origin ma""in`, "ask"},
		// Ordinary work, which holds some of the same characters, still runs.
		{"work", "shell", "git clone https://git.sr.ht/~someone/repo", "allow"},
		{"work", "shell", `git commit -m "Fix add's test"`, "allow"},
		{"work", "shell", `git commit -m 'Say "hi"'`, "allow"},
		{"work", "shell", `git commit -m "Handle {id} in paths"`, "allow"},
		{"work", "shell", "git diff stash@{0}", "allow"},
		{"work", "shell", "git show HEAD@{1}", "allow"},
		{"work", "shell", "bin/task run x -- npx vitest run", "allow"},
		{"work", "shell", "cat a.{go", "allow"},
		{"work", "shell", "npx cowsay hi", "ask"},
		{"work", "shell", "git config core.hooksPath x", "ask"},
		{"work", "shell", "git config user.name x --global", "ask"},
		{"work", "shell", "git config user.email x -f y", "ask"},
		{"work", "shell", "git config user.name --unset", "ask"},
		{"work", "shell", `git config user.name x "--global"`, "ask"},
		{"work", "shell", "git config user.name x '--global'", "ask"},
		{"work", "shell", `git config user.name "--unset"`, "ask"},
		{"work", "shell", "git config user.name x\t--global", "ask"},
		{"work", "shell", `git config user.name x \--global`, "ask"},
		{"work", "shell", "git config user.name x {--global,}", "ask"},
		{"work", "shell", "git config user.name x {y,--global}", "ask"},
		{"work", "shell", "git config user.email a-b@example.com", "allow"},
		{"work", "shell", "rg --pre x foo", "ask"},
		{"work", "shell", "git diff --output=/tmp/x", "ask"},
		{"work", "shell", "bin/task start station x", "allow"},
		{"work", "shell", "bin/task run x -- go test ./...", "allow"},
		{"work", "shell", "bin/task run --node 26 x -- npm test", "allow"},
		{"work", "shell", "bin/task run x -- make deploy-preview", "allow"},
		{"work", "shell", "bin/task run x -- git push -u origin spanwire-1", "allow"},
		{"work", "shell", "bin/task run x -- gh pr create --draft --title x", "allow"},
		{"work", "shell", "bin/task run x -- curl https://example.com", "ask"},
		{"work", "shell", "bin/task run x -- git push origin main", "ask"},
		{"work", "shell", "bin/task run x -- gh pr create --title x", "ask"},
		{"work", "shell", "bin/task run x -- curl y -- go test", "ask"},
		{"work", "shell", "bin/task run x", "ask"},
		{"work", "shell", "cat add.go", "allow"},
		{"work", "shell", "cat internal/a.go", "allow"},
		{"work", "shell", "go test ./...", "allow"},
		{"work", "shell", "git log main..spanwire-1", "allow"},
		{"work", "shell", "git diff main...spanwire-1", "allow"},
		{"work", "shell", "cat ../x", "ask"},
		{"work", "shell", "cat a/../../x", "ask"},
		{"work", "shell", "ls ..", "ask"},
		{"work", "shell", "cat /etc/passwd", "ask"},
		{"work", "shell", "rg --files /", "ask"},
		{"work", "shell", "git diff --no-index --output-indicator-new=x /etc/hosts a", "ask"},
		{"work", "shell", "cat \"/etc/passwd\"", "ask"},
		{"work", "shell", "cat '/etc/passwd'", "ask"},
		{"work", "shell", "git -C=/x status", "ask"},
		{"work", "shell", "cat ~/.ssh/id_ed25519", "ask"},
		{"work", "shell", "bin/task run x -- cat /etc/passwd", "ask"},
		{"work", "shell", "git push origin --delete main", "ask"},
		{"work", "shell", "git status && touch x", "ask"},
		{"work", "shell", "git status; touch x", "ask"},
		{"work", "shell", "git log | sh", "ask"},
		{"work", "shell", "git log $(touch x)", "ask"},
		{"work", "shell", "git diff `touch x`", "ask"},
		{"work", "shell", "git status > x", "ask"},
		{"work", "shell", "cat < /etc/passwd", "ask"},
		{"work", "shell", "git status\ntouch x", "ask"},
		{"work", "shell", "git status & touch x", "ask"},
		{"work", "shell", "rm -rf /", "ask"},
		{"work", "shell", "curl https://example.com", "ask"},
		{"work", "shell", "git statusx", "ask"},
		{"yolo", "shell", "rm -rf build", "allow"},
		{"yolo", "edit", "/etc/hosts", "allow"},
	} {
		if got := effect(t, cfg, c.mode, c.action, c.resource); got != c.want {
			t.Errorf("%s: %s %q is %s, want %s", c.mode, c.action, c.resource, got, c.want)
		}
	}
	agents := cfg["agents"].(map[string]any)
	for _, hidden := range []string{"build", "plan", "general", "explore"} {
		if agents[hidden].(map[string]any)["hidden"] != true {
			t.Errorf("%s not hidden", hidden)
		}
	}
	if cfg["default_agent"] != "work" || cfg["model"] != "station/m" {
		t.Errorf("%v %v", cfg["default_agent"], cfg["model"])
	}
}

// Only a task's session, which has a folder of its own, clones and installs without asking (ADR 0063): in every other
// session, as in one before the hub names tasks, both ask.
func TestOpenCodeSetUpOnlyForTasks(t *testing.T) {
	o := OpenCode{Model: "m", DataDir: t.TempDir()}
	for task, want := range map[bool]string{false: "ask", true: "allow"} {
		var cfg struct {
			Agents map[string]struct{ Permissions []openCodeRule }
		}
		content, _ := envOf(o.startEnv(t.Context(), task), "OPENCODE_CONFIG_CONTENT")
		if err := json.Unmarshal([]byte(content), &cfg); err != nil {
			t.Fatal(err)
		}
		for command, want := range map[string]string{"git clone https://github.com/a/b": want, "npm ci": want,
			"bin/task run x -- git clone https://github.com/a/b": want, "bin/task run x -- npm ci": want, "git status": "allow"} {
			got := "ask" // the base rule
			for _, r := range cfg.Agents["work"].Permissions {
				if r.Action == "shell" && openCodeMatch(r.Resource, command) {
					got = r.Effect
				}
			}
			if got != want {
				t.Errorf("task %v: %q is %s, want %s", task, command, got, want)
			}
		}
	}
}

// OpenCode's environment holds the station's configuration with the model server but not its key, which is in a
// variable of its own; a project's and the person's configuration are off, and so are free models and updates.
func TestOpenCodeEnv(t *testing.T) {
	o := OpenCode{Command: "/opt/opencode", BaseURL: "http://127.0.0.1:8090/v1", Model: "m", APIKey: "sk-secret", DataDir: "/var/lib/station", Env: []string{"PATH=/usr/bin"}}
	env := openCodeEnv(o)
	content, _ := envOf(env, "OPENCODE_CONFIG_CONTENT")
	if !strings.Contains(content, `"baseURL":"http://127.0.0.1:8090/v1"`) || strings.Contains(content, "sk-secret") {
		t.Fatalf("config %s", content)
	}
	for k, v := range map[string]string{"OPENCODE_DISABLE_PROJECT_CONFIG": "1", "OPENCODE_DISABLE_CLAUDE_CODE": "1", "OPENCODE_DISABLE_FREE_MODELS": "1",
		"OPENCODE_DISABLE_AUTOUPDATE": "1", "OPENCODE_DISABLE_MODELS_FETCH": "1", OpenCodeKeyEnv: "sk-secret", "PATH": "/usr/bin",
		"OPENCODE_CONFIG_DIR": "/var/lib/station/opencode/config", "XDG_DATA_HOME": "/var/lib/station/opencode/data",
		"GIT_CONFIG_KEY_0": "push.default", "GIT_CONFIG_VALUE_0": "nothing"} {
		if got, _ := envOf(env, k); got != v {
			t.Errorf("%s=%q", k, got)
		}
	}
	o.APIKey = ""
	if got, _ := envOf(openCodeEnv(o), OpenCodeKeyEnv); got != "none" {
		t.Errorf("no key: %q", got)
	}
	agents, _, _ := Agents(RunnerConfig{OpenCode: &o}, nil)
	if _, ok := agents[agent.OpenCode]; !ok {
		t.Fatal("no OpenCode runner")
	}
}

// CheckOpenCode offers only OpenCode 2.x from the version its safeguards were checked with.
func TestCheckOpenCode(t *testing.T) {
	o := OpenCode{Command: "/opt/opencode", Env: []string{"HOME=/home/you"}}
	for out, ok := range map[string]bool{"opencode v2.6.7\n": true, "2.7.0": true, "opencode v2.6.6": false, "1.19.6": false, "opencode v3.0.0": false, "opencode": false, "": false} {
		r := &versionRunner{out: out}
		if err := CheckOpenCode(context.Background(), r, o); (err == nil) != ok {
			t.Errorf("%q: %v", out, err)
		}
		if len(r.cmds) != 1 || r.cmds[0].Name != o.Command || !slices.Equal(r.cmds[0].Args, []string{"--version"}) {
			t.Errorf("%q: ran %+v", out, r.cmds)
		}
	}
	if err := CheckOpenCode(context.Background(), &versionRunner{out: "2.6.7", err: errors.New("exit 1")}, o); err == nil {
		t.Error("an opencode that fails was offered")
	}
}
