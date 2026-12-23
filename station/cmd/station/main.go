// Command station connects this machine's Claude Code sessions to Spanwire.
//
//	station install --url <spanwire url> --start-dir <dir> [--name <name>] [--expect-org <org>] [--expect-handle <handle>]
//	    [--claude <command>] [--claude-config-dir <folder>] [--done-after 2h]
//	station uninstall [--name <name>] [--keep-config]
//	station status [--name <name>]
//	station run [--name <name>] [--config <file>]
//	station snapshot [--name <name>] [--config <file>] [--start-dir <dir>]
//	station version
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/Spanwire/station/station/internal/appstop"
	"github.com/Spanwire/station/station/internal/claude"
	"github.com/Spanwire/station/station/internal/config"
	"github.com/Spanwire/station/station/internal/hub"
	"github.com/Spanwire/station/station/internal/service"
	"github.com/Spanwire/station/station/internal/station"
	"github.com/Spanwire/station/station/internal/supervisor"
	"github.com/Spanwire/station/station/internal/wire"
)

// version is set at build time: -ldflags "-X main.version=v0.1.0".
var version = "dev"

// The service manager (systemd, launchd) as install, uninstall, status and sessions reach it; tests replace it.
var (
	installService   = service.Install
	uninstallService = service.Uninstall
	serviceStatus    = service.Status
	runService       = service.Run
	interactive      = service.Interactive
	// supervisorWait is how long run waits for the supervisor to answer before it starts the station.
	supervisorWait = 10 * time.Second
)

const usage = `station connects this machine's Claude Code sessions to Spanwire.

  station install --url <spanwire url> --start-dir <dir> [--name <name>]
        [--expect-org <id or name>] [--expect-handle <handle>] [--claude <command>] [--claude-config-dir <folder>] [--done-after 2h] [--allow-http]
        [--root <folder>]... [--allow-bypass] [--no-slash-commands] [--runner acp|stream-json] [--node <command>]
        [--boundary connected|presence|local] [--approve]
        save the configuration and run the station as a service, with a second service that holds
        its driven sessions. Without a token it pairs: it prints a code and a link, you approve it
        in Spanwire, and it gets its token; with STATION_TOKEN=sta_… (or --token - on stdin) it doesn't
  station uninstall [--name <name>] [--keep-config]
        stop and remove the service (and its configuration)
  station status [--name <name>]     the configuration (token cut short) and the service
  station run [--name <name>] [--config <file>]
        run in the foreground; what the service runs
  station sessions [--name <name>] [--config <file>]
        hold the driven sessions' processes; what the second service runs
  station snapshot [--name <name>] [--config <file>] [--start-dir <dir>]
        print what the station would send, as JSON, without connecting
  station check clear [--name <name>] [--config <file>] [--verbose] [--no-remote-control]
        check that /clear works with this machine's Claude Code: starts a driven session with
        Remote Control (without it: --no-remote-control), clears it and checks the split; run it after
        updating Claude Code or the station
  station version

--name runs one of several stations on this machine, each with its own configuration and service,
e.g. one per Claude Code setup; without it, the default station.
`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	var err error
	switch cmd, args := os.Args[1], os.Args[2:]; cmd {
	case "install":
		err = install(args, os.Stdout)
	case "uninstall":
		err = uninstall(args, os.Stdout)
	case "status":
		err = status(args, os.Stdout)
	case "run":
		err = runCmd(args)
	case "snapshot":
		err = snapshotCmd(args, os.Stdout)
	case "sessions":
		err = sessionsCmd(args)
	case "check":
		err = checkCmd(args, os.Stdout)
	case "mcp": // Spanwire's MCP server in a session of a station set to approve (ADR 0024), not for people
		err = mcpCmd(os.Stdin, os.Stdout)
	case appstop.Command: // the driven sessions' UserPromptSubmit hook (ADR 0022), not for people
		err = appStopCmd(args, os.Stdin, os.Stdout)
	case "version", "--version", "-v":
		fmt.Println(version)
	case "help", "--help", "-h":
		fmt.Print(usage)
	default:
		fmt.Fprintf(os.Stderr, "station: unknown command %q\n\n%s", cmd, usage)
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "station:", err)
		os.Exit(1)
	}
}

func root() bool { return os.Geteuid() == 0 }

func home() string {
	h, err := os.UserHomeDir()
	if err != nil {
		return "/"
	}
	return h
}

// instanceFlags adds --name and --config to fs; after fs.Parse, resolve checks the name and fills the
// configuration file's default for it.
func instanceFlags(fs *flag.FlagSet, configHelp string) (name, cfgPath *string, resolve func() error) {
	name = fs.String("name", "", "the station's name, for several stations on one machine (lowercase letters, digits, dashes); empty: the default station")
	cfgPath = fs.String("config", "", configHelp+" (default "+config.DefaultPath(root(), home())+", or <name>.json next to it)")
	return name, cfgPath, func() error {
		if err := config.CheckName(*name); err != nil {
			return err
		}
		if *cfgPath == "" {
			*cfgPath = config.PathFor(root(), home(), *name)
		}
		return nil
	}
}

func spec(name, cfgPath string, cfg config.Config) (service.Spec, error) {
	exe, err := service.Executable()
	if err != nil {
		return service.Spec{}, err
	}
	return service.Spec{Executable: exe, Instance: name, ConfigPath: cfgPath, Home: cfg.Home, Path: cfg.Path, Root: root()}, nil
}

// resolveClaude finds the claude command: claude on PATH when cmd is empty, otherwise cmd, a name on PATH or a
// path. It must be an executable file, e.g. a wrapper script that sets up one Claude Code setup.
func resolveClaude(cmd string, lookPath func(string) (string, error)) (string, error) {
	if cmd == "" {
		p, err := lookPath("claude")
		if err != nil {
			return "", errors.New("claude is not on PATH: install Claude Code first, then run station install from the same shell, or pass --claude <command>")
		}
		return filepath.Abs(p)
	}
	p := expandHome(cmd)
	if !strings.ContainsRune(p, filepath.Separator) {
		found, err := lookPath(p)
		if err != nil {
			return "", fmt.Errorf("--claude %s: not found on PATH; %s", cmd, notAFile)
		}
		p = found
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(abs)
	if err != nil || !info.Mode().IsRegular() || info.Mode()&0o111 == 0 {
		return "", fmt.Errorf("--claude %s is not an executable file; %s", abs, notAFile)
	}
	return abs, nil
}

const notAFile = "a shell alias or function can't be started by a service: put the command in a script " +
	"(#!/bin/sh, then the command with \"$@\" at its end), make it executable with chmod +x, and pass its path"

// resolveConfigDir is Claude Code's configuration folder for --claude-config-dir: ~/.claude when empty.
func resolveConfigDir(dir, home string) (string, error) {
	if dir == "" {
		return filepath.Join(home, ".claude"), nil
	}
	return filepath.Abs(expandHome(dir))
}

// expandHome expands a leading ~/, which the shell leaves alone in --flag=~/…
func expandHome(p string) string {
	if p == "~" {
		return home()
	}
	if strings.HasPrefix(p, "~/") {
		return filepath.Join(home(), p[2:])
	}
	return p
}

func install(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("install", flag.ContinueOnError)
	url := fs.String("url", "", "Spanwire's address, e.g. https://spanwire.example.org")
	token := fs.String("token", "", "the station token from Spanwire; better: set STATION_TOKEN, or pass - to read it from stdin")
	startDir := fs.String("start-dir", "", "the folder new sessions start in; Claude Code must trust it")
	doneAfter := fs.Duration("done-after", 2*time.Hour, "how long a session is idle, with nothing open, before it is done")
	allowHTTP := fs.Bool("allow-http", false, "permit plain http to a Spanwire on the local network (private, loopback or link-local addresses), e.g. before TLS is set up; the token then travels unencrypted")
	claudeCmd := fs.String("claude", "", "the Claude Code command this station runs, a name on PATH or a path (default: claude on PATH)")
	claudeConfigDir := fs.String("claude-config-dir", "", "Claude Code's configuration folder, which holds its sessions and transcripts (default ~/.claude); passed to claude as CLAUDE_CONFIG_DIR")
	var roots stringList
	fs.Var(&roots, "root", "a folder driven sessions may work in, or below; repeat for several (default: --start-dir)")
	allowBypass := fs.Bool("allow-bypass", false, "permit driven sessions in the permission mode bypassPermissions")
	noSlash := fs.Bool("no-slash-commands", false, "refuse driven sessions' prompts that start with \"/\" (Claude Code's own commands, /plugin among them, which can install programs); by default whoever may direct the station may run them")
	runnerFlag := fs.String("runner", "", "how driven sessions run Claude Code: acp or stream-json (default: acp when Node.js 22 or newer is installed, else stream-json)")
	nodeCmd := fs.String("node", "", "Node.js for the ACP adapter, a name on PATH or a path (default: node on PATH)")
	boundary := fs.String("boundary", "connected", "what reaches Spanwire: connected (everything), presence (only online and how many sessions need you; no commands) or local (nothing: no token, no --url); changed only by installing again")
	expectOrg := fs.String("expect-org", "", "pairing: add the station only if it is approved into this organization (its id or name); needed without a terminal to ask on")
	expectHandle := fs.String("expect-handle", "", "pairing: add the station only if this person (their handle) approves it; needed without a terminal to ask on")
	approve := fs.Bool("approve", false, "macOS: keep the tokens of named sessions' agents in the station and ask you (Touch ID, or Spanwire's app) before a message or a search leaves; nothing leaves when nobody can answer")
	name, cfgPath, resolve := instanceFlags(fs, "where to save the configuration")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := resolve(); err != nil {
		return err
	}
	b := wire.Boundary(*boundary)
	tok, err := installToken(b, *token, out)
	if err != nil {
		return err
	}
	if (*url == "" && b != wire.Local) || *startDir == "" {
		return errors.New("install needs --url and --start-dir")
	}
	if runtime.GOOS == "darwin" && root() {
		return errors.New("on macOS, run station install as the user who uses claude, without sudo")
	}
	dir, err := filepath.Abs(*startDir)
	if err != nil {
		return err
	}
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return fmt.Errorf("--start-dir %s is not a folder", dir)
	}
	if *doneAfter < time.Minute {
		return errors.New("--done-after must be at least 1m")
	}
	cfg := config.Config{
		URL: *url, Token: tok, StartDir: dir, AllowHTTP: *allowHTTP, DoneAfterMinutes: int(doneAfter.Minutes()), Home: home(),
		BinTask: station.DefaultBinTask(dir), Path: os.Getenv("PATH"),
	}
	cfg.Approve = *approve
	cfg.AllowBypass, cfg.Runner, cfg.DataDir = *allowBypass, *runnerFlag, config.DataDirFor(root(), home(), *name)
	if b != wire.Connected {
		cfg.Boundary = b // a connected station's file stays as it was
	}
	if err := drivenConfig(&cfg, roots, *noSlash, *nodeCmd, exec.LookPath, out); err != nil {
		return err
	}
	claudePath, err := resolveClaude(*claudeCmd, exec.LookPath)
	if err != nil {
		return err
	}
	cfg.Claude = claudePath
	if cfg.ClaudeConfigDir, err = resolveConfigDir(*claudeConfigDir, cfg.Home); err != nil {
		return err
	}
	if info, err := os.Stat(cfg.ClaudeConfigDir); err != nil || !info.IsDir() {
		fmt.Fprintf(out, "note: %s is not a folder yet; the station sees sessions once Claude Code has created it\n", cfg.ClaudeConfigDir)
	}
	if !strings.Contains(":"+cfg.Path+":", ":"+filepath.Dir(claudePath)+":") {
		cfg.Path = filepath.Dir(claudePath) + ":" + cfg.Path
	}
	for _, c := range []struct {
		field *string
		name  string
	}{{&cfg.Git, "git"}, {&cfg.Gh, "gh"}, {&cfg.Tmux, "tmux"}} {
		if p, err := exec.LookPath(c.name); err == nil {
			*c.field = p
		} else {
			fmt.Fprintf(out, "note: %s is not on PATH; the station reports what needs it as unknown until it is installed\n", c.name)
		}
	}
	cfg = cfg.WithDefaults(home())
	if err := cfg.ValidateExceptToken(); err != nil {
		return err
	}
	if !trusted(claude.GlobalConfigFile(cfg.Home, cfg.ClaudeConfigDir), dir) {
		fmt.Fprintf(out, "note: Claude Code does not trust %s yet. Run `claude` there once and accept the trust prompt, or starting sessions fails.\n", dir)
	}
	if cfg.Unencrypted() {
		if err := config.ResolveLocal(cfg.URL); err != nil {
			return err
		}
		fmt.Fprintf(out, "warning: %s is plain http: the station token travels unencrypted on your network. Switch to https as soon as you can.\n", cfg.URL)
	}
	want := expectation{org: *expectOrg, handle: *expectHandle}
	if cfg.Token != "" && want.set() {
		return errors.New("--expect-org and --expect-handle check who approves a pairing; with a token there is none")
	}
	if cfg.Token == "" && b != wire.Local {
		if cfg.Token, err = pairForInstall(cfg, *name, want, out); err != nil {
			return err
		}
	}
	if err := cfg.Validate(); err != nil {
		return err
	}
	if old, err := config.Load(*cfgPath, home()); err == nil && old.Approve && !cfg.Approve {
		fmt.Fprintln(out, "warning: approve was on and is now off: named sessions get their agents' tokens and send without asking you. Install again with --approve to keep it.")
	}
	if err := config.Save(*cfgPath, cfg); err != nil {
		return err
	}
	fmt.Fprintf(out, "saved %s (readable only by you)\n", *cfgPath)

	firstContact(cfg, out)

	sp, err := spec(*name, *cfgPath, cfg)
	if err != nil {
		return err
	}
	sessions := sp
	sessions.Sessions = true
	if err := installService(sessions); err != nil {
		return fmt.Errorf("installing the service for driven sessions: %w", err)
	}
	fmt.Fprintf(out, "installed and started the service %s (%s)\n", service.SessionsName(*name), serviceStatus(sessions))
	if err := installService(sp); err != nil {
		return fmt.Errorf("installing the service: %w", err)
	}
	fmt.Fprintf(out, "installed and started the service %s (%s)\n", service.Name(*name), serviceStatus(sp))
	if !root() && isLinux() {
		fmt.Fprintf(out, "note: so it keeps running after you log out: sudo loginctl enable-linger %s\n", os.Getenv("USER"))
	}
	return nil
}

func uninstall(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("uninstall", flag.ContinueOnError)
	name, cfgPath, resolve := instanceFlags(fs, "the configuration file")
	keep := fs.Bool("keep-config", false, "keep the configuration file (it holds the token)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := resolve(); err != nil {
		return err
	}
	sp, err := spec(*name, *cfgPath, config.Config{})
	if err != nil {
		return err
	}
	if err := uninstallService(sp); err != nil {
		return err
	}
	fmt.Fprintf(out, "removed the service %s\n", service.Name(*name))
	sessions := sp
	sessions.Sessions = true
	if err := uninstallService(sessions); err != nil {
		return err
	}
	fmt.Fprintf(out, "removed the service %s, which ended the driven sessions\n", service.SessionsName(*name))
	if !*keep {
		if err := os.Remove(*cfgPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		fmt.Fprintf(out, "removed %s\n", *cfgPath)
	}
	return nil
}

func status(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	name, cfgPath, resolve := instanceFlags(fs, "the configuration file")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := resolve(); err != nil {
		return err
	}
	fmt.Fprintf(out, "version   %s\nconfig    %s\n", version, *cfgPath)
	cfg, err := config.Load(*cfgPath, home())
	if err != nil {
		fmt.Fprintf(out, "          %v\n", err)
	} else {
		r := cfg.Redacted()
		fmt.Fprintf(out, "spanwire  %s\ntoken     %s\nboundary  %s\napprove   %t\nstart dir %s\ndone after %d min\nclaude    %s\nclaude config %s\n",
			r.URL, r.Token, r.Bound(), r.Approve, r.StartDir, r.DoneAfterMinutes, r.Claude, r.ClaudeConfigDir)
	}
	sp, err := spec(*name, *cfgPath, cfg)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "service   %s: %s\n", service.Name(*name), serviceStatus(sp))
	sessions := sp
	sessions.Sessions = true
	fmt.Fprintf(out, "service   %s: %s\n", service.SessionsName(*name), serviceStatus(sessions))
	return nil
}

// drivenConfig sets what driven sessions get from install's flags: slash commands off with noSlash, the roots
// (absolute, each a folder), and node found on PATH, or a note why sessions run through stream-json.
func drivenConfig(cfg *config.Config, roots []string, noSlash bool, node string, lookPath func(string) (string, error), out io.Writer) error {
	if noSlash {
		off := false
		cfg.AllowSlashCommands = &off
	}
	for _, r := range roots {
		abs, err := filepath.Abs(expandHome(r))
		if err != nil {
			return err
		}
		if info, err := os.Stat(abs); err != nil || !info.IsDir() {
			return fmt.Errorf("--root %s is not a folder", abs)
		}
		cfg.Roots = append(cfg.Roots, abs)
	}
	if node == "" {
		node = "node"
	}
	if p, err := lookPath(node); err == nil {
		cfg.Node = p
	} else if cfg.Runner != "stream-json" {
		fmt.Fprintf(out, "note: %s is not on PATH; driven sessions run Claude Code through stream-json until Node.js 22 or newer is installed\n", node)
	}
	return nil
}

// sessionsCmd runs the supervisor of driven sessions on the socket in the station's data folder.
func sessionsCmd(args []string) error {
	fs := flag.NewFlagSet("sessions", flag.ContinueOnError)
	name, cfgPath, resolve := instanceFlags(fs, "the configuration file")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := resolve(); err != nil {
		return err
	}
	cfg, err := loadInstance(*cfgPath, *name)
	if err != nil {
		return err
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	sp, err := spec(*name, *cfgPath, cfg)
	if err != nil {
		return err
	}
	sp.Sessions = true
	return runService(sp, func(ctx context.Context) error { return supervisor.Serve(ctx, station.SocketPath(cfg), log) })
}

func snapshotCmd(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("snapshot", flag.ContinueOnError)
	_, cfgPath, resolve := instanceFlags(fs, "the configuration file; without one, defaults and the flags below")
	startDir := fs.String("start-dir", "", "the start folder, when there is no configuration")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := resolve(); err != nil {
		return err
	}
	cfg, err := config.Load(*cfgPath, home())
	if errors.Is(err, os.ErrNotExist) {
		cfg = config.Config{StartDir: *startDir}
		cfg.BinTask = station.DefaultBinTask(*startDir)
		cfg = cfg.WithDefaults(home())
	} else if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	s := station.Build(cfg, version).Builder.Build(ctx, true)
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	return enc.Encode(s)
}

// installToken reads the token for a station that connects, "" when it pairs; a local one takes none (ADR 0017).
func installToken(b wire.Boundary, flagValue string, out io.Writer) (string, error) {
	if b != wire.Local {
		return readToken(flagValue, os.Getenv("STATION_TOKEN"), os.Stdin, out)
	}
	if flagValue != "" {
		return "", errors.New("--boundary local: the station never connects, so it takes no --token")
	}
	return "", nil
}

// firstContact sends Spanwire what the boundary lets out, so the station shows there before its service runs: the
// first snapshot, a presence report, or, for a local station, nothing.
func firstContact(cfg config.Config, out io.Writer) {
	if cfg.Bound() == wire.Local {
		fmt.Fprintln(out, "boundary local: this station never connects to Spanwire; its sessions stay on this machine")
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	snap := station.Build(cfg, version).Builder.Build(ctx, true)
	client := &hub.Client{URL: cfg.URL, Token: cfg.Token, Version: version, Boundary: cfg.Bound()}
	if cfg.Unencrypted() {
		client.HTTP = hub.LocalNetworkHTTP()
	}
	if cfg.Bound() == wire.PresenceOnly {
		if err := client.PostPresence(ctx, station.NeedsYou(snap)); err != nil {
			fmt.Fprintf(out, "warning: Spanwire did not take a first presence report: %v\nThe service is installed anyway and keeps trying.\n", err)
			return
		}
		fmt.Fprintln(out, "Spanwire hears only that this station is online and how many sessions need you; its sessions stay on this machine")
		return
	}
	if err := client.PostSnapshot(ctx, snap); err != nil {
		fmt.Fprintf(out, "warning: Spanwire did not take a first snapshot: %v\nThe service is installed anyway and keeps trying.\n", err)
	} else {
		fmt.Fprintf(out, "Spanwire has this station's %d sessions\n", len(snap.Sessions))
	}
}

// readToken takes the token from STATION_TOKEN, from stdin with --token -, or, with a warning, from --token itself,
// where it stays in the shell's history and shows in the process list while install runs. Without one it is "":
// install pairs (Spanwire #398).
func readToken(flagValue, env string, stdin io.Reader, out io.Writer) (string, error) {
	switch {
	case flagValue == "-":
		line, err := bufio.NewReader(stdin).ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return "", err
		}
		flagValue = strings.TrimSpace(line)
		if flagValue == "" {
			return "", errors.New("--token -: no token on stdin")
		}
		return flagValue, nil
	case flagValue != "":
		fmt.Fprintln(out, "warning: a token on the command line stays in your shell history; next time use STATION_TOKEN=… or --token - and paste it")
		return flagValue, nil
	case env != "":
		return strings.TrimSpace(env), nil
	}
	return "", nil
}

// trusted reports whether Claude Code trusts dir: its global settings file (claude.GlobalConfigFile, ~/.claude.json)
// records an accepted trust prompt per folder. Unknown means trusted, so a format change does not block installing.
func trusted(globalConfig, dir string) bool {
	data, err := os.ReadFile(globalConfig)
	if err != nil {
		return true
	}
	var c struct {
		Projects map[string]struct {
			HasTrustDialogAccepted *bool `json:"hasTrustDialogAccepted"`
		} `json:"projects"`
	}
	if json.Unmarshal(data, &c) != nil || c.Projects == nil {
		return true
	}
	for d := dir; ; d = filepath.Dir(d) {
		if p, ok := c.Projects[d]; ok && p.HasTrustDialogAccepted != nil && *p.HasTrustDialogAccepted {
			return true
		}
		if d == filepath.Dir(d) {
			return false
		}
	}
}

func isLinux() bool { return runtime.GOOS == "linux" }
