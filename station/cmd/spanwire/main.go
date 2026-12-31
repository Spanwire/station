// Command spanwire connects this machine's Claude Code sessions to Spanwire.
//
//	spanwire install --url <spanwire url> --start-dir <dir> [--name <name>] [--expect-org <org>] [--expect-handle <handle>]
//	    [--claude <command>] [--claude-config-dir <folder>] [--done-after 2h]
//	    [--qwen-code-url <url> --qwen-code-model <model> [--qwen-code <command>]]
//	    [--opencode-url <url> --opencode-model <model> [--opencode <command>] [--opencode-allow-command <command>]… [--opencode-images] [--opencode-web-search <id>]]
//	spanwire uninstall [--name <name>] [--keep-config]
//	spanwire status [--name <name>]
//	spanwire run [--name <name>] [--config <file>]
//	spanwire snapshot [--name <name>] [--config <file>] [--start-dir <dir>]
//	spanwire containers on | off | status [--name <name>] [--config <file>]
//	spanwire folder add [<path>] | remove <path> | list [--name <name>] [--config <file>]
//	spanwire list [--json]
//	spanwire version
package main

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Spanwire/cli/station/internal/agent"
	"github.com/Spanwire/cli/station/internal/appstop"
	"github.com/Spanwire/cli/station/internal/claude"
	"github.com/Spanwire/cli/station/internal/config"
	"github.com/Spanwire/cli/station/internal/driver"
	"github.com/Spanwire/cli/station/internal/hub"
	"github.com/Spanwire/cli/station/internal/service"
	"github.com/Spanwire/cli/station/internal/station"
	"github.com/Spanwire/cli/station/internal/supervisor"
	"github.com/Spanwire/cli/station/internal/wire"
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

const usage = `spanwire connects this machine's Claude Code sessions to Spanwire.

  spanwire install --url <spanwire url> --start-dir <dir> [--name <name>] [--expect-org <id or name>] [--expect-handle <handle>]
        [--claude <command>] [--claude-config-dir <folder>] [--done-after 2h] [--allow-http]
        [--root <folder>]... [--allow-bypass] [--no-slash-commands] [--runner acp|stream-json] [--node <command>]
        [--boundary connected|presence|local] [--approve] [--no-updates]
        [--qwen-code-url <model server> --qwen-code-model <model> [--qwen-code <command>]]
        [--opencode-url <model server> --opencode-model <model> [--opencode <command>] [--opencode-allow-command <command>]… [--opencode-images] [--opencode-web-search <id>]]
        save the configuration and run the station as a service, with a second service that holds
        its driven sessions; without SPANWIRE_STATION_TOKEN=sta_… (or --token - on stdin) it pairs: you approve its code in Spanwire
        with SPANWIRE_SET_UP_KEY=… (or --set-up-key - on stdin) and no token it sets itself up with a set-up key:
        Spanwire gives it its own station and token, with nobody at a page (--station-name for the name it gets there)
        installing again keeps the agents, the approved folders (without --root), the running driven sessions,
        every flag you don't give again, and at the same address the token (--token "" pairs anew)
        an agent is set up when any of its flags is given, then its url and its model are both needed; the key of a
        model server is never a flag nor printed, it comes from QWEN_CODE_API_KEY or SPANWIRE_OPENCODE_API_KEY, and
        removing an agent stays with spanwire agent <id> --off. Claude Code is always one of them.
  spanwire uninstall [--name <name>] [--keep-config]
        stop and remove the service (and its configuration)
  spanwire status [--name <name>]     the configuration (token cut short) and the service
  spanwire run [--name <name>] [--config <file>]
        run in the foreground; what the service runs
  spanwire sessions [--name <name>] [--config <file>]
        hold the driven sessions' processes; what the second service runs
  spanwire snapshot [--name <name>] [--config <file>] [--start-dir <dir>]
        print what the station would send, as JSON, without connecting
  spanwire check clear [--name <name>] [--config <file>] [--verbose] [--no-remote-control]
        check that /clear works with this machine's Claude Code: starts a driven session with
        Remote Control (without it: --no-remote-control), clears it and checks the split; run it after
        updating Claude Code or the station
  spanwire folder add [<path>] [--name <name>] [--config <file>]
        let driven sessions start in <path> (default: the current folder) and below it, once you
        confirm it (macOS: Touch ID or your password; else on the terminal); the running station
        uses it at once
  spanwire folder remove <path> [--name <name>] [--config <file>]
  spanwire folder list [--name <name>] [--config <file>]
        the station's approved folders, one absolute path per line
  spanwire agent qwen-code --url <model server> --model <model> [--command <qwen>] [--name <name>] [--config <file>]
  spanwire agent qwen-code --off [--name <name>] [--config <file>]
  spanwire agent list [--name <name>] [--config <file>]
        let driven sessions run Qwen Code next to Claude Code, asking the OpenAI-compatible model server
        at <model server> (its key, if it wants one, in QWEN_CODE_API_KEY), once you confirm it as for
        folder add; the station offers it from its next start, with Qwen Code 0.31.1 or later. It runs
        in Qwen Code's safe mode, so a project's settings can't loosen it: QWEN.md, the project's other
        instructions, skills and extensions are not loaded. A session starts in mode default (asks
        before every edit and command); its auto mode runs commands such as rm -rf and curl unasked
        agent list says why an agent it is set up for is not offered, a reason a service's log hides on macOS
  spanwire agent opencode --url <model server> --model <model> [--command <opencode>] [--allow-command <command>]… [--images] [--web-search <id>] [--name <name>] [--config <file>]
  spanwire agent opencode --off [--name <name>] [--config <file>]
        let driven sessions run OpenCode, asking the OpenAI-compatible model server at <model server>
        (its key, if it wants one, in SPANWIRE_OPENCODE_API_KEY), once you confirm it as for folder add;
        the station offers it from its next start, with OpenCode 2.6.7 or later 2.x. A project's and
        your own OpenCode settings are not read. A session starts in mode work: edits in its folder
        and ordinary commands (git, gh reading and draft pull requests, tests, linters, builds) run
        without asking, everything else asks; --allow-command adds a command to that list. Tests and
        builds run the project's own code. OpenCode is told that the model takes text only: a session goes on
        after it opened an image, and Spanwire offers none to send; --images says that the model and its
        server take images. Web search is off, because it sends the agent's words to an outside service;
        --web-search <id> (e.g. exa) names the provider it searches through
  spanwire containers on [--memory 8g] [--new-token] [--name <name>] [--config <file>]
  spanwire containers off [--name <name>] [--config <file>]
  spanwire containers status [--name <name>] [--config <file>]
        run new driven sessions in containers of their own, with rootless Podman 5 or newer (Linux, and a station
        that doesn't run as root), from the station's next start. A session started in Spanwire runs on its starter's
        own token from their account there, kept in memory only. For sessions started on this machine, on asks for
        the token of your claude setup-token (or reads it from CLAUDE_CODE_OAUTH_TOKEN) and keeps it in the station's
        data folder; you may leave it out. on builds the sessions' image. A session works in its own clone of its folder's repository and sees none of this
        machine's files; it can read that token. Results leave it through Git. It has no Remote Control, connectors or
        plugins, and only Claude Code runs there. Removing the session destroys the container and everything in it;
        when that holds work that is nowhere else, Spanwire asks first. When Podman can't start a container, no session
        starts. After off, new sessions run on the machine again; those that began in a container stay in theirs
  spanwire add <ssh host> [--name <name>] [--start-dir <folder>] [--root <folder>]… [--boundary connected|presence|local]
        [--url <spanwire url>] [--allow-http]
        add a station to another machine with your own ssh: it looks at the machine, shows what it will run there
        and asks, installs the released station, pairs it on your terminal and says whether Claude Code there is
        signed in. It never uses sudo. --url defaults to the address of this machine's station; put ~ in quotes
  spanwire list [--json]
        the stations installed on this machine: name, boundary, Spanwire's address (never the token)

  Without a person (Ansible and other set-up tools): root writes what a station may do to
        /etc/spanwire-managed/<uid>/<name>.json (config.json for the default station), <uid> being the id
        of the user the station runs as; the station reads it when it starts:
          {"folders": ["/srv/work"],
           "openCode": {"command": "/usr/local/bin/opencode", "baseUrl": "http://127.0.0.1:8090/v1", "model": "<model>"}}
        "tasks": {"at_once": 1, "hours": "19:00-07:00"} limits the tasks Spanwire hands the station, as the same
        field of the station's configuration does (and in its place).
        "wakeOnLan": false keeps the machine's network from Spanwire, so that it can't be woken over it, and
        sends no wake-up packet for another machine; it too stands in place of the configuration's.
        "containers": true runs new driven sessions in containers, as containers on does, false on the machine;
        Podman must be there. It carries no token: a session in a container still needs one, set with containers on.
        "updates": false keeps Spanwire from asking the station to update itself, as install's --no-updates does.
        Every field may be left out. "folders" are all the folders driven sessions may work in, instead of those
        added here; "openCode" and "qwenCode" (with "apiKey" if wanted, and "allowCommands", "images": true and
        "webSearch": "<provider>" for OpenCode) replace the agent set here. Only root may be able to write the file and the folders above it, none of them a link,
        and the station's user must be able to read it. Otherwise no driven session can start, and the log says why

  spanwire acp [--url <spanwire url>] [--token-file <file>]
        Spanwire as one ACP agent on stdio, for your ACP client (Zed, JetBrains, a terminal client):
        every driven session you may drive, on every station; the token comes from SPANWIRE_TOKEN
        (an API token, swp_…) or --token-file
  spanwire version

--name runs one of several stations on this machine, each with its own configuration and service,
e.g. one per Claude Code setup; without it, the default station.

Installed as spanwire too (ADR 0078's one CLI): spanwire acp, and spanwire station <command> for the above.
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
	case "add":
		err = stationAdd(args, os.Stdin, os.Stdout)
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
	case "folder":
		err = folderCmd(args, os.Stdout)
	case "agent":
		err = agentCmd(args, os.Stdout)
	case "containers":
		err = containersCmd(args, os.Stdin, os.Stdout)
	case "list":
		err = listCmd(args, os.Stdout)
	case "check":
		err = checkCmd(args, os.Stdout)
	case "acp":
		err = acpCmd(args, os.Stdin, os.Stdout)
	case "mcp": // Spanwire's MCP server in a session of a station set to approve (ADR 0024), not for people
		err = mcpCmd(os.Stdin, os.Stdout)
	case appstop.Command: // the driven sessions' UserPromptSubmit hook (ADR 0022), not for people
		err = appStopCmd(args, os.Stdin, os.Stdout)
	case "git-credential": // git's credential helper in a driven session with a repository token (ADR 0059), not for people
		err = gitCredentialCmd(args, os.Stdin, os.Stdout)
	case "version", "--version", "-v":
		fmt.Println(version)
	case "help", "--help", "-h":
		fmt.Print(usage)
	default:
		fmt.Fprintf(os.Stderr, "%s: unknown command %q\n\n%s", filepath.Base(os.Args[0]), cmd, usage)
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, filepath.Base(os.Args[0])+":", err)
		os.Exit(1)
	}
}

// root says whether the station runs as root; a variable so tests run as a user wherever they run.
var root = func() bool { return os.Geteuid() == 0 }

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

func install(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("install", flag.ContinueOnError)
	url := fs.String("url", "", "Spanwire's address, e.g. https://spanwire.example.org")
	token := fs.String("token", "", "the station token from Spanwire; better: set SPANWIRE_STATION_TOKEN, or pass - to read it from stdin")
	setupKey := fs.String("set-up-key", "", "read a set-up key from stdin (the key never goes on the command line; better: "+setUpKeyEnv+"=…): Spanwire then gives this station its own token, with nobody at a page")
	stationName := fs.String("station-name", "", "the name this station gets in Spanwire when it sets itself up with a set-up key (default: this machine's name)")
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
	approve := fs.Bool("approve", false, "macOS: keep the tokens of named sessions' agents in the station and ask you (Touch ID, or Spanwire's app) before a message or a search leaves; nothing leaves when nobody can answer")
	noUpdates := fs.Bool("no-updates", false, "refuse to update the station when Spanwire asks; by default whoever may change its settings there may have it run its package manager (Homebrew or apt), which brings the latest release")
	name, cfgPath, resolve := instanceFlags(fs, "where to save the configuration")
	want := expectFlags(fs)
	agents := installAgentFlags(fs)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := resolve(); err != nil {
		return err
	}
	// The set-up key comes from the environment or stdin, never from an argument, and is refused next to a token:
	// install takes one or the other, before anything is sent.
	setUpKey, err := readSetUpKey(*setupKey, os.Getenv(setUpKeyEnv), os.Stdin)
	if err != nil {
		return err
	}
	if setUpKey != "" && (*token != "" || os.Getenv("SPANWIRE_STATION_TOKEN") != "") {
		return errors.New("install takes a set-up key or a token, not both: leave out the token (unset SPANWIRE_STATION_TOKEN, drop --token), " +
			"or leave out the set-up key (unset " + setUpKeyEnv + ", drop --set-up-key -)")
	}
	newStart := *startDir != ""
	oldToken, err := keepFlags(fs, *cfgPath, want.set(), out)
	if err != nil {
		return err
	}
	managed, _, err := readManaged(*name)
	if err != nil {
		return fmt.Errorf("the administrator's file can't be used, so the station would let no session start: %w", err)
	}
	b := wire.Boundary(*boundary)
	if setUpKey != "" && b == wire.Local {
		return errors.New("--boundary local: the station never connects, so it takes no set-up key")
	}
	if setUpKey != "" && want.set() {
		return errors.New("--expect-org and --expect-handle check who approves a pairing; with a set-up key there is none")
	}
	tok := oldToken
	if tok == "" {
		if tok, err = installToken(b, *token, out); err != nil {
			return err
		}
	}
	if (*url == "" && b != wire.Local) || *startDir == "" {
		return errors.New("install needs --url and --start-dir")
	}
	if runtime.GOOS == "darwin" && root() {
		return errors.New("on macOS, run spanwire install as the user who uses claude, without sudo")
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
	cfg.Approve, cfg.ManagedFolders = *approve, managed.Folders != nil
	cfg.AllowBypass, cfg.Runner, cfg.DataDir = *allowBypass, *runnerFlag, config.DataDirFor(root(), home(), *name)
	if *noUpdates {
		cfg.Updates = new(bool)
	}
	if b != wire.Connected {
		cfg.Boundary = b // a connected station's file stays as it was
	}
	if err := drivenConfig(&cfg, roots, *noSlash, *nodeCmd, exec.LookPath); err != nil {
		return err
	}
	if err := keepBefore(&cfg, *cfgPath, newStart, out); err != nil {
		return err
	}
	nodeNote(cfg, *nodeCmd, out)
	if err := installAgents(&cfg, *name, agents, out); err != nil {
		return err
	}
	if err := claudeSetup(&cfg, *claudeCmd, *claudeConfigDir, out); err != nil {
		return err
	}
	findTools(&cfg, out)
	cfg = cfg.WithDefaults(home())
	if err := cfg.ValidateExceptToken(); err != nil {
		return err
	}
	if err := reachChecks(cfg, dir, out); err != nil {
		return err
	}
	// The token install saves: one from a set-up key when the station has none and a key was given, one from a
	// pairing as before, or the one the installation was given or kept. A kept token is not asked about before
	// Spanwire answers it: the set-up key is used only when that answer is 401 (firstContact below).
	paired, via := false, "pairing"
	switch {
	case setUpKey != "" && cfg.Token == "":
		tok, err := setUpForInstall(cfg, *name, *cfgPath, resolveStationName(*stationName), setUpKey, out)
		if err != nil {
			return err
		}
		cfg.Token, paired, via = tok, true, "set-up"
		if err := cfg.Validate(); err != nil {
			return err
		}
	case setUpKey != "":
		if err := cfg.Validate(); err != nil {
			return err
		}
	default:
		paired, err = tokenOrPair(&cfg, *name, *want, out)
		if err != nil {
			return err
		}
	}
	if err := saveInstall(*name, *cfgPath, cfg, paired, via, out); err != nil {
		return err
	}

	if err := firstContact(cfg, out); err != nil && setUpKey != "" && errors.Is(err, hub.ErrUnauthorized) {
		fmt.Fprintln(out, "Spanwire refused the station's token; setting the station up again with the set-up key")
		tok, err := setUpForInstall(cfg, *name, *cfgPath, resolveStationName(*stationName), setUpKey, out)
		if err != nil {
			return err
		}
		cfg.Token = tok
		if err := config.Save(*cfgPath, cfg); err != nil {
			return err
		}
		fmt.Fprintf(out, "saved %s with the new token\n", *cfgPath)
		firstContact(cfg, out)
	}

	return startServices(*name, *cfgPath, cfg, out)
}

// keepBefore gives cfg what the configuration it replaces says and install has no flag for, or was given none: the
// agents, the approved folders, the plugins to keep, the idle time, the limits on tasks, waking and clearing up. Installing again then drops none of them.
func keepBefore(cfg *config.Config, cfgPath string, newStart bool, out io.Writer) error {
	old, err := config.Load(cfgPath, home())
	if errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		fmt.Fprintf(out, "warning: the configuration before can't be read, so its agents and folders are not kept: %v\n", err)
		return nil
	}
	cfg.QwenCode, cfg.OpenCode, cfg.KeepPlugins, cfg.StopIdleAfterMinutes, cfg.Tasks = old.QwenCode, old.OpenCode, old.KeepPlugins, old.StopIdleAfterMinutes, old.Tasks
	cfg.WakeOnLAN, cfg.WorkingCopies, cfg.Containers = old.WakeOnLAN, old.WorkingCopies, old.Containers
	if len(cfg.Roots) > 0 {
		return nil
	}
	approved, _, err := config.ReadApproved(cfg.DataDir)
	if err != nil {
		return err
	}
	cfg.Roots, _ = config.SplitApproved(old.Roots, approved)
	start, err := config.ResolveFolder(cfg.StartDir)
	if err != nil {
		return err
	}
	if newStart && config.CoveredBy(start, cfg.Roots) == "" { // a start folder install was given, asked for like any other
		cfg.Roots = append([]string{cfg.StartDir}, cfg.Roots...)
	}
	return nil
}

// keepFlags sets every flag install wasn't given to what the configuration it replaces says, and names them. It
// returns that configuration's token when the station goes on with it: no other was given, nobody is to approve a new
// pairing (pairs), and the address is the same, so a token never reaches another hub.
func keepFlags(fs *flag.FlagSet, cfgPath string, pairs bool, out io.Writer) (token string, err error) {
	old, err := config.Load(cfgPath, home())
	if err != nil {
		return "", nil // a first install; one that can't be read is reported by keepBefore
	}
	was := map[string]string{
		"boundary": string(old.Bound()), "start-dir": old.StartDir, "url": old.URL, "done-after": fmt.Sprintf("%dm", old.DoneAfterMinutes),
		"claude": old.Claude, "claude-config-dir": old.ClaudeConfigDir, "runner": old.Runner,
		"approve": strconv.FormatBool(old.Approve), "allow-bypass": strconv.FormatBool(old.AllowBypass), "allow-http": strconv.FormatBool(old.AllowHTTP),
		"no-slash-commands": strconv.FormatBool(old.AllowSlashCommands != nil && !*old.AllowSlashCommands),
		"no-updates":        strconv.FormatBool(old.Updates != nil && !*old.Updates),
	}
	given := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { given[f.Name] = true })
	if fs.Lookup("boundary").Value.String() == string(wire.Local) || given["url"] {
		delete(was, "url")
		delete(was, "allow-http") // it was permitted for the old address
	}
	var kept []string
	for _, name := range slices.Sorted(maps.Keys(was)) {
		if given[name] || was[name] == "" || fs.Lookup(name).Value.String() == was[name] {
			continue
		}
		if err := fs.Set(name, was[name]); err != nil {
			return "", fmt.Errorf("keeping --%s: %w", name, err)
		}
		kept = append(kept, "--"+name)
	}
	same := old.Token != "" && fs.Lookup("url").Value.String() == old.URL && fs.Lookup("boundary").Value.String() != string(wire.Local)
	if same && !pairs && !given["token"] && os.Getenv("SPANWIRE_STATION_TOKEN") == "" {
		token = old.Token
		kept = append(kept, "the token")
	}
	if len(kept) > 0 {
		fmt.Fprintf(out, "kept from the station before: %s\n", strings.Join(kept, ", "))
	}
	return token, nil
}

// claudeSetup finds the Claude Code this station runs and its configuration folder, and puts its folder on the
// station's PATH.
func claudeSetup(cfg *config.Config, claudeCmd, claudeConfigDir string, out io.Writer) error {
	claudePath, err := resolveClaude(claudeCmd, exec.LookPath)
	if err != nil {
		return err
	}
	cfg.Claude = claudePath
	if cfg.ClaudeConfigDir, err = resolveConfigDir(claudeConfigDir, cfg.Home); err != nil {
		return err
	}
	if info, err := os.Stat(cfg.ClaudeConfigDir); err != nil || !info.IsDir() {
		fmt.Fprintf(out, "note: %s is not a folder yet; the station sees sessions once Claude Code has created it\n", cfg.ClaudeConfigDir)
	}
	if !strings.Contains(":"+cfg.Path+":", ":"+filepath.Dir(claudePath)+":") {
		cfg.Path = filepath.Dir(claudePath) + ":" + cfg.Path
	}
	return nil
}

// findTools notes where git, gh and tmux are; one that is missing is only reported.
func findTools(cfg *config.Config, out io.Writer) {
	tools := []struct {
		field *string
		name  string
	}{{&cfg.Git, "git"}, {&cfg.Gh, "gh"}, {&cfg.Tmux, "tmux"}}
	for _, c := range tools {
		p, err := exec.LookPath(c.name)
		if err != nil {
			fmt.Fprintf(out, "note: %s is not on PATH; the station reports what needs it as unknown until it is installed\n", c.name)
			continue
		}
		*c.field = p
	}
}

// reachChecks warns when Claude Code doesn't trust the start folder yet, and allows plain http only to a Spanwire
// on the local network, with a warning.
func reachChecks(cfg config.Config, dir string, out io.Writer) error {
	if !trusted(claude.GlobalConfigFile(cfg.Home, cfg.ClaudeConfigDir), dir) {
		fmt.Fprintf(out, "note: Claude Code does not trust %s yet. Run `claude` there once and accept the trust prompt, or starting sessions fails.\n", dir)
	}
	if !cfg.Unencrypted() {
		return nil
	}
	if err := config.ResolveLocal(cfg.URL); err != nil {
		return err
	}
	fmt.Fprintf(out, "warning: %s is plain http: the station token travels unencrypted on your network. Switch to https as soon as you can.\n", cfg.URL)
	return nil
}

// saveInstall writes the configuration and its approved folders; a token just paired or set up for is dropped, and
// said so, when the folders can't be approved.
func saveInstall(name, cfgPath string, cfg config.Config, paired bool, via string, out io.Writer) error {
	if old, err := config.Load(cfgPath, home()); err == nil && old.Approve && !cfg.Approve {
		fmt.Fprintln(out, "warning: approve was on and is now off: named sessions get their agents' tokens and send without asking you. Install again with --approve to keep it.")
	}
	approved, err := installApproved(name, cfgPath, cfg)
	if err != nil {
		return dropped(paired, via, err)
	}
	if err := config.Save(cfgPath, cfg); err != nil {
		return err
	}
	if err := config.WriteApproved(cfg.DataDir, approved); err != nil {
		return err
	}
	fmt.Fprintf(out, "saved %s (readable only by you)\n", cfgPath)
	return nil
}

// heldSessions is how many running processes the supervisor on socket holds, 0 when none answers.
func heldSessions(socket string) int {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	procs, _ := supervisor.Dial(socket).List(ctx)
	n := 0
	for _, p := range procs {
		if p.Running {
			n++
		}
	}
	return n
}

// startServices installs and starts the service for driven sessions and the station's own.
func startServices(name, cfgPath string, cfg config.Config, out io.Writer) error {
	sp, err := spec(name, cfgPath, cfg)
	if err != nil {
		return err
	}
	sessions := sp
	sessions.Sessions = true
	if n := heldSessions(station.SocketPath(cfg)); n > 0 && serviceStatus(sessions) != "not installed" {
		fmt.Fprintf(out, "left the service %s as it is: it holds %d running sessions, which installing it again would end\n", service.SessionsName(name), n)
	} else {
		if err := installService(sessions); err != nil {
			return fmt.Errorf("installing the service for driven sessions: %w", err)
		}
		fmt.Fprintf(out, "installed and started the service %s (%s)\n", service.SessionsName(name), serviceStatus(sessions))
	}
	if err := installService(sp); err != nil {
		return fmt.Errorf("installing the service: %w", err)
	}
	fmt.Fprintf(out, "installed and started the service %s (%s)\n", service.Name(name), serviceStatus(sp))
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
		if err := os.Remove(installSecretPath(*cfgPath)); err == nil {
			fmt.Fprintf(out, "removed %s\n", installSecretPath(*cfgPath))
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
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
// (absolute, each a folder), and node found on PATH.
func drivenConfig(cfg *config.Config, roots []string, noSlash bool, node string, lookPath func(string) (string, error)) error {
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
	if p, err := lookPath(cmp.Or(node, "node")); err == nil {
		cfg.Node = p
	}
	return nil
}

// nodeNote says what a station without Node.js on PATH does without it. It comes after the configuration before was
// kept, which says whether sessions run in containers; then only sessions that began on the machine need it.
func nodeNote(cfg config.Config, node string, out io.Writer) {
	if cfg.Node != "" || cfg.Runner == "stream-json" {
		return
	}
	effect := "driven sessions run Claude Code through stream-json"
	if cfg.Contains() {
		if !driver.NeedsNode(&agent.Registry{Path: filepath.Join(cfg.DataDir, "sessions.json")}) {
			return
		}
		effect = "the driven sessions that began on this machine can't go on"
	}
	fmt.Fprintf(out, "note: %s is not on PATH; %s until Node.js 22 or newer is installed\n", cmp.Or(node, "node"), effect)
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
	name, cfgPath, resolve := instanceFlags(fs, "the configuration file; without one, defaults and the flags below")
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
	if cfg, err = withManaged(cfg, *name); err != nil {
		fmt.Fprintln(os.Stderr, "warning:", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	s := station.Build(cfg, version).Builder.Build(ctx, true)
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	return enc.Encode(s)
}

// firstContact sends Spanwire what the boundary lets out, so the station shows there before its service runs: the
// first snapshot, a presence report, or, for a local station, nothing. It returns the error of that call when
// Spanwire did not take it, so install can answer a refused token with the set-up key.
func firstContact(cfg config.Config, out io.Writer) error {
	if cfg.Bound() == wire.Local {
		fmt.Fprintln(out, "boundary local: this station never connects to Spanwire; its sessions stay on this machine")
		return nil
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
			return err
		}
		fmt.Fprintln(out, "Spanwire hears only that this station is online and how many sessions need you; its sessions stay on this machine")
		return nil
	}
	if err := client.PostSnapshot(ctx, snap); err != nil {
		fmt.Fprintf(out, "warning: Spanwire did not take a first snapshot: %v\nThe service is installed anyway and keeps trying.\n", err)
		return err
	}
	fmt.Fprintf(out, "Spanwire has this station's %d sessions\n", len(snap.Sessions))
	return nil
}

// readToken takes the token from SPANWIRE_STATION_TOKEN, from stdin with --token -, or, with a warning, from --token itself,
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
		fmt.Fprintln(out, "warning: a token on the command line stays in your shell history; next time use SPANWIRE_STATION_TOKEN=… or --token - and paste it")
		return flagValue, nil
	case env != "":
		return strings.TrimSpace(env), nil
	}
	return "", nil
}

func isLinux() bool { return runtime.GOOS == "linux" }
