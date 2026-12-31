package station

import (
	"context"
	"crypto/sha256"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/Spanwire/station/station/internal/agent"
	"github.com/Spanwire/station/station/internal/agent/acprunner"
	"github.com/Spanwire/station/station/internal/agent/record"
	"github.com/Spanwire/station/station/internal/agent/streamjson"
	"github.com/Spanwire/station/station/internal/agent/waiting"
	"github.com/Spanwire/station/station/internal/approval"
	"github.com/Spanwire/station/station/internal/appstop"
	"github.com/Spanwire/station/station/internal/claude"
	"github.com/Spanwire/station/station/internal/config"
	"github.com/Spanwire/station/station/internal/connectors"
	"github.com/Spanwire/station/station/internal/container"
	"github.com/Spanwire/station/station/internal/driver"
	"github.com/Spanwire/station/station/internal/gitcred"
	"github.com/Spanwire/station/station/internal/hub"
	"github.com/Spanwire/station/station/internal/proc"
	"github.com/Spanwire/station/station/internal/run"
	"github.com/Spanwire/station/station/internal/supervisor"
	"github.com/Spanwire/station/station/internal/wire"
)

// SocketPath is where the supervisor of the station's driven sessions answers.
func SocketPath(cfg config.Config) string { return filepath.Join(cfg.DataDir, "sessions.sock") }

// Driver builds the driver of driven sessions: their processes are held by the supervisor whenever it answers, else
// by the station itself (they then end with it), and they run through the ACP adapter when it can run, else
// stream-json.
// local, when not nil, gets driven sessions' messages too: the local door's.
// claimed, when not nil, is told when an answer to an agent's request was passed on: the local door's ShowClaimed.
// ap asks the person before a session's send or search leaves, on a station set to approve.
// f is the configuration file the person changes the station's folders in (ADR 0025): a start outside them names
// the command that adds one, and on a station set to approve, Touch ID may let it in.
func Driver(ctx context.Context, cfg config.Config, version string, client *hub.Client, changed func(), local driver.Poster, claimed func(context.Context, wire.Claimed), ap approval.Approver, f Folders, gitCall func(string, claude.GitCall), taskFolder func(string, string), log *slog.Logger) *driver.Driver {
	// A hand-approved folder is held where its links lead (#118); the administrator's folders stay as written, each
	// only while its path has no link in it (ADR 0037).
	roots := agent.NewRoots(cfg.Roots)
	if !f.Managed {
		roots = agent.NewRoots(agent.ResolveFolders(cfg.Roots))
	}
	sp := spawner(ctx, cfg, log)
	rc, stopDir := runnerConfig(ctx, cfg, version, roots, ap, log)
	creds := gitCredentials(ctx, cfg, log)
	rc.GitEnv = driver.GitEnv(creds)
	env := rc.Env
	agents, chosen, reason := driver.Agents(rc, sp)
	boxes := Podman(cfg, log)
	if boxes != nil {
		agents[driver.RunnerContainer] = driver.ContainerAgent(rc, boxes, sp)
		go func() { _ = boxes.Ready(ctx) }() // builds the image after an update, before a start needs it
	}
	if chosen == driver.RunnerStreamJSON {
		log.Warn("driven sessions run through stream-json", "reason", reason)
	}
	// A presence-only or local station's driven sessions get no session token, so no Spanwire MCP server (ADR 0017),
	// and their messages stay on this machine.
	var post driver.Poster = client
	var tokens driver.TokenSource = client
	await := true
	if cfg.Bound() != wire.Connected {
		post, tokens, await = keptOnMachine{}, nil, false
	}
	// A presence-only station's sessions the person named work as agents of those names (protocol 10, ADR 0077).
	var named driver.NamedAgents
	if cfg.Bound() == wire.PresenceOnly {
		named = client
	}
	if local != nil {
		post = tee{hub: post, local: local}
	}
	var d *driver.Driver
	var outside func(context.Context, string) (bool, error)
	if held, ok := ap.(*approval.Held); ok && held != nil && f.Path != "" && !f.Managed {
		outside = outsideFolder(held, f, func(r []string) { d.SetRoots(r) })
	}
	registry := &agent.Registry{Path: filepath.Join(cfg.DataDir, "sessions.json")}
	d = driver.New(driver.Options{
		LiveRoots: roots, AddFolder: addCommand(f.Name), ManagedFolders: f.Managed, OutsideFolder: outside,
		Registry: registry, Agents: agents, Runner: chosen, RunnerReason: reason, Models: agentModels(cfg),
		Roots: cfg.Roots, AllowBypass: cfg.AllowBypass, NoSlashCommands: !cfg.SlashCommands(), AllowHTTP: cfg.AllowHTTP, SettingsPath: filepath.Join(cfg.DataDir, "settings.json"), StopIdleAfterMinutes: cfg.StopIdleAfter(), AppStopDir: stopDir, History: streamjson.TranscriptHistory(cfg.ClaudeConfigDir), Histories: map[string]streamjson.History{agent.QwenCode: acprunner.QwenHistory(cfg.Home)}, Spawner: sp,
		Records:    &record.Store{Dir: filepath.Join(cfg.DataDir, "history"), Log: log},
		Waiting:    &waiting.Store{Dir: filepath.Join(cfg.DataDir, "waiting"), Log: log},
		Connectors: connectorsFor(cfg), KeepPlugins: cfg.KeepPlugins,
		Post: post, Tokens: tokens, Named: named, RelayedAgents: cfg.Approve, Changed: changed, Log: log, AwaitListing: await, RunningAs: runningAs(cfg.ClaudeConfigDir), OnMachine: onMachine(cfg.ClaudeConfigDir),
		ClaudeVersion: claude.CLI{Runner: run.Exec{}, Command: cfg.Claude, Env: env}.Version,
		Git:           cfg.Git, Run: run.Exec{}, WorkingCopies: cfg.CopiesLimit(), GitCall: gitCall, TaskFolder: taskFolder, GitCredentials: creds,
		Answered: claimed, Containers: boxes, Contain: cfg.Contains(),
	})
	if creds != nil {
		creds.SetPidOf(d.ProcessPid) // only a session's own process and what it runs get its token
	}
	if chosen == driver.RunnerInstalling {
		// npm may take minutes: the station answers commands meanwhile, and new sessions use stream-json
		go installACP(ctx, d, rc, sp, !cfg.Contains() || driver.NeedsNode(registry), log)
	}
	return d
}

// Podman is what runs the station's sessions in containers (ADR 0065); nil on a station that isn't set up for it.
func Podman(cfg config.Config, log *slog.Logger) *container.Podman {
	if cfg.Containers == nil {
		return nil
	}
	return &container.Podman{Command: cfg.Containers.Podman, Memory: cfg.Containers.Memory, DataDir: cfg.DataDir, Run: run.Exec{}, Log: log,
		Host: container.Host{OS: runtime.GOOS, UID: os.Geteuid()}}
}

// gitCredentials is where a connected station keeps its sessions' repository tokens and answers their git (protocol
// 19, ADR 0059); nil on a station that doesn't connect, whose sessions have no tasks, or when it can't listen. Tokens
// from before a restart are gone: Spanwire gives them again.
func gitCredentials(ctx context.Context, cfg config.Config, log *slog.Logger) *gitcred.Store {
	if cfg.Bound() != wire.Connected || cfg.Token == "" {
		return nil
	}
	exe, err := os.Executable()
	if err != nil {
		log.Warn("driven sessions: no repository tokens for tasks", "error", err)
		return nil
	}
	// the handles' key comes from the station's token, so they hold over a restart and nobody without it can work one out
	key := sha256.Sum256([]byte("spanwire station git-credential\x00" + cfg.Token))
	s := gitcred.New(key[:], cfg.DataDir, exe)
	s.Log = log
	s.Clear()
	ready := make(chan error, 1)
	go func() {
		err := s.Listen(ctx, log, ready)
		if err != nil && ctx.Err() == nil {
			log.Warn("driven sessions: repository tokens' socket ended", "error", err)
		}
		s.Clear()
	}()
	if err := <-ready; err != nil {
		log.Warn("driven sessions: no repository tokens for tasks", "error", err)
		return nil
	}
	return s
}

// runnerConfig is how driven sessions' processes run, and the folder the app-stop hook leaves its marks in ("" when
// the hook can't be installed).
func runnerConfig(ctx context.Context, cfg config.Config, version string, roots *agent.Roots, ap approval.Approver, log *slog.Logger) (driver.RunnerConfig, string) {
	env := append([]string{config.SessionEnv + "=1"}, cfg.ClaudeEnv()...) // every session's: station folder add refuses there
	if cfg.Path != "" {
		env = append(env, "PATH="+cfg.Path)
	}
	stopDir := filepath.Join(cfg.DataDir, "app-stop")
	rc := driver.RunnerConfig{Runner: cfg.Runner, Node: cfg.Node, DataDir: cfg.DataDir, Claude: cfg.Claude,
		Env: env, Roots: cfg.Roots, LiveRoots: roots, AllowBypass: cfg.AllowBypass, Version: version,
		ClaudeVersion: claude.CLI{Runner: run.Exec{}, Command: cfg.Claude, Env: env}.Version,
		Relay:         relayFor(ctx, cfg, version, ap, log)}
	if q := cfg.QwenCode; q != nil {
		path, err := driver.WriteQwenSettings(cfg.DataDir) // the station's own settings, above the person's, in its data folder
		if err == nil {
			var qc *driver.Qwen
			if qc, err = OfferQwen(ctx, cfg, *q, path, run.Exec{}); err == nil {
				rc.Qwen = qc
			}
		}
		if err != nil {
			log.Warn("driven sessions: Qwen Code is not offered", "reason", err.Error())
		}
	}
	if o := cfg.OpenCode; o != nil {
		oc := &driver.OpenCode{Command: o.Command, BaseURL: o.BaseURL, Model: o.Model, APIKey: o.APIKey, AllowCommands: o.AllowCommands, Images: o.Images, WebSearch: o.WebSearch,
			DataDir: cfg.DataDir, Env: otherAgentEnv(cfg)}
		if err := driver.CheckOpenCode(ctx, run.Exec{}, *oc); err != nil {
			log.Warn("driven sessions: OpenCode is not offered", "reason", err.Error())
		} else {
			rc.OpenCode = oc
		}
	}
	if exe, err := os.Executable(); err == nil {
		rc.Settings = appstop.Settings(exe, stopDir)
	} else {
		log.Warn("driven sessions: /stop from the Claude app won't work", "error", err)
		stopDir = ""
	}
	return rc, stopDir
}

// OfferQwen is Qwen Code as this station's driven sessions would run it, or the reason they can't: it builds the
// Qwen Code from the configuration and checks that it runs and is new enough (driver.CheckQwen, ADR 0035). It writes
// nothing: systemSettings is the station's own settings file, which only the station writes (driver.WriteQwenSettings)
// and passes here so that the check reads the station's settings and not the person's; a person's own command, such
// as `station agent list`, passes "" and writes nothing (Spanwire #101).
// The station logs a reason it does not offer one, and `station agent list` shows the same.
func OfferQwen(ctx context.Context, cfg config.Config, q config.QwenCode, systemSettings string, r run.Runner) (*driver.Qwen, error) {
	qc := &driver.Qwen{Command: q.Command, BaseURL: q.BaseURL, Model: q.Model, APIKey: q.APIKey, Env: otherAgentEnv(cfg), SystemSettings: systemSettings}
	if err := driver.CheckQwen(ctx, r, *qc); err != nil {
		return nil, err
	}
	return qc, nil
}

// otherAgentEnv is the environment of an agent other than Claude Code: the sessions' marker and PATH, without Claude
// Code's configuration folder.
func otherAgentEnv(cfg config.Config) []string {
	env := []string{config.SessionEnv + "=1"}
	if cfg.Path != "" {
		env = append(env, "PATH="+cfg.Path)
	}
	return env
}

// agentModels are the models the station's owner set for the agents that run the station's model, by kind id, for
// the station's offer and the filter: Qwen Code's, when it is set up.
func agentModels(cfg config.Config) map[string]string {
	models := map[string]string{}
	if cfg.QwenCode != nil {
		models[agent.QwenCode] = cfg.QwenCode.Model
	}
	if cfg.OpenCode != nil {
		models[agent.OpenCode] = driver.OpenCodeModel(cfg.OpenCode.Model)
	}
	return models
}

// connectorsFor is the Claude configuration the station's Claude Code runs with, where the offer of connectors and
// plugins is read (ADR 0020).
func connectorsFor(cfg config.Config) *connectors.Config {
	c := connectors.For(cfg.Home, cfg.ClaudeConfigDir, cfg.DefaultClaudeConfigDir())
	return &c
}

// keptOnMachine takes driven sessions' messages and sends them nowhere: the station's boundary keeps them here. The
// driver still keeps the last ones of each session for a replay.
type keptOnMachine struct{}

func (keptOnMachine) PostACP(context.Context, wire.ACPBatch) error { return nil }

// runningAs reads which Claude Code session a driven session's process runs as now, and whether it is busy, from
// Claude Code's session files (the ACP adapter's Claude Code is its child): /clear changes it (ADR 0015, 0016).
func runningAs(configDir string) func(ctx context.Context, pid int) driver.Running {
	return func(ctx context.Context, pid int) driver.Running {
		if pid <= 0 {
			return driver.Running{}
		}
		procs, err := proc.List(ctx, run.Exec{})
		if err != nil {
			return driver.Running{}
		}
		f, ok := claude.RunningAs(claude.SessionsDir(configDir), procs, pid)
		if !ok {
			return driver.Running{}
		}
		r := driver.Running{SessionID: f.SessionID, Name: f.Name, Busy: f.Busy()}
		if fi, err := os.Stat(claude.FindTranscript(configDir, f.Cwd, f.SessionID)); err == nil {
			r.Wrote = fi.ModTime()
		}
		return r
	}
}

// spawner holds the driven sessions' processes: the supervisor whenever it answers, else the station itself. It is
// asked for each new process, not once, so a station that started before its supervisor answered (at boot) does not
// hold every session itself until its next restart, which would end them.
func spawner(ctx context.Context, cfg config.Config, log *slog.Logger) agent.Spawner {
	socket := SocketPath(cfg)
	if supervisor.Available(ctx, socket) {
		log.Info("driven sessions are held by the supervisor", "socket", socket)
	} else {
		log.Warn("no supervisor answers yet; driven sessions started before it does end when the station stops", "socket", socket,
			"fix", "station status shows whether the service spanwire-station-sessions runs; station install again installs it (the token from the config with --token -)")
	}
	return supervisor.OrDirect(socket, log)
}

// installACP installs the ACP adapter and switches the driver to it, or to stream-json when that fails; needed says
// whether any session runs on this machine through it, else a failure is nothing to warn of.
func installACP(ctx context.Context, d *driver.Driver, rc driver.RunnerConfig, sp agent.Spawner, needed bool, log *slog.Logger) {
	prepare, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	a, err := driver.InstallACP(prepare, rc, run.Exec{}, sp)
	if err != nil {
		if needed {
			log.Warn("driven sessions run through stream-json", "reason", err.Error())
		}
		d.UseRunner(driver.RunnerStreamJSON, nil, err.Error())
		return
	}
	log.Info("driven sessions run through the ACP adapter")
	d.UseRunner(driver.RunnerACP, a, "")
}

// onMachine says whether Claude Code keeps a conversation of that id in its folder configDir.
func onMachine(configDir string) func(sessionID string) bool {
	return func(id string) bool {
		_, err := os.Stat(claude.FindTranscript(configDir, "", id))
		return err == nil
	}
}
