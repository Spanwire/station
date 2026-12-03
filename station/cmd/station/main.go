// Command station connects this machine's Claude Code sessions to Spanwire.
//
//	STATION_TOKEN=sta_… station install --url <spanwire url> --start-dir <dir> [--done-after 2h]
//	station uninstall [--keep-config]
//	station status
//	station run [--config <file>]
//	station snapshot [--config <file>] [--start-dir <dir>]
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

	"github.com/Spanwire/station/station/internal/config"
	"github.com/Spanwire/station/station/internal/hub"
	"github.com/Spanwire/station/station/internal/service"
	"github.com/Spanwire/station/station/internal/station"
)

// version is set at build time: -ldflags "-X main.version=v0.1.0".
var version = "dev"

const usage = `station connects this machine's Claude Code sessions to Spanwire.

  STATION_TOKEN=sta_… station install --url <spanwire url> --start-dir <dir> [--done-after 2h] [--allow-http]
        save the configuration and run the station as a service; the token comes from STATION_TOKEN,
        or from stdin with --token -
  station uninstall [--keep-config]   stop and remove the service (and its configuration)
  station status                      the configuration (token cut short) and the service
  station run [--config <file>]       run in the foreground; what the service runs
  station snapshot [--config <file>] [--start-dir <dir>]
        print what the station would send, as JSON, without connecting
  station version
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

func defaultConfig() string { return config.DefaultPath(root(), home()) }

func spec(cfgPath string, cfg config.Config) (service.Spec, error) {
	exe, err := service.Executable()
	if err != nil {
		return service.Spec{}, err
	}
	return service.Spec{Executable: exe, ConfigPath: cfgPath, Home: cfg.Home, Path: cfg.Path, Root: root()}, nil
}

func install(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("install", flag.ContinueOnError)
	url := fs.String("url", "", "Spanwire's address, e.g. https://spanwire.example.org")
	token := fs.String("token", "", "the station token from Spanwire; better: set STATION_TOKEN, or pass - to read it from stdin")
	startDir := fs.String("start-dir", "", "the folder new sessions start in; Claude Code must trust it")
	doneAfter := fs.Duration("done-after", 2*time.Hour, "how long a session is idle, with nothing open, before it is done")
	allowHTTP := fs.Bool("allow-http", false, "permit plain http to a Spanwire on the local network (private, loopback or link-local addresses), e.g. before TLS is set up; the token then travels unencrypted")
	cfgPath := fs.String("config", defaultConfig(), "where to save the configuration")
	if err := fs.Parse(args); err != nil {
		return err
	}
	tok, err := readToken(*token, os.Getenv("STATION_TOKEN"), os.Stdin, out)
	if err != nil {
		return err
	}
	if *url == "" || *startDir == "" {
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
	claudePath, err := exec.LookPath("claude")
	if err != nil {
		return errors.New("claude is not on PATH: install Claude Code first, then run station install from the same shell")
	}
	cfg.Claude = claudePath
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
	if err := cfg.Validate(); err != nil {
		return err
	}
	if !trusted(cfg.Home, dir) {
		fmt.Fprintf(out, "note: Claude Code does not trust %s yet. Run `claude` there once and accept the trust prompt, or starting sessions fails.\n", dir)
	}
	if cfg.Unencrypted() {
		if err := config.ResolveLocal(cfg.URL); err != nil {
			return err
		}
		fmt.Fprintf(out, "warning: %s is plain http: the station token travels unencrypted on your network. Switch to https as soon as you can.\n", cfg.URL)
	}
	if err := config.Save(*cfgPath, cfg); err != nil {
		return err
	}
	fmt.Fprintf(out, "saved %s (readable only by you)\n", *cfgPath)

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	snap := station.Build(cfg, version).Builder.Build(ctx, true)
	client := &hub.Client{URL: cfg.URL, Token: cfg.Token, Version: version}
	if cfg.Unencrypted() {
		client.HTTP = hub.LocalNetworkHTTP()
	}
	if err := client.PostSnapshot(ctx, snap); err != nil {
		fmt.Fprintf(out, "warning: Spanwire did not take a first snapshot: %v\nThe service is installed anyway and keeps trying.\n", err)
	} else {
		fmt.Fprintf(out, "Spanwire has this station's %d sessions\n", len(snap.Sessions))
	}

	sp, err := spec(*cfgPath, cfg)
	if err != nil {
		return err
	}
	if err := service.Install(sp); err != nil {
		return fmt.Errorf("installing the service: %w", err)
	}
	fmt.Fprintf(out, "installed and started the service %s (%s)\n", service.Name, service.Status(sp))
	if !root() && isLinux() {
		fmt.Fprintf(out, "note: so it keeps running after you log out: sudo loginctl enable-linger %s\n", os.Getenv("USER"))
	}
	return nil
}

func uninstall(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("uninstall", flag.ContinueOnError)
	cfgPath := fs.String("config", defaultConfig(), "the configuration file")
	keep := fs.Bool("keep-config", false, "keep the configuration file (it holds the token)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	sp, err := spec(*cfgPath, config.Config{})
	if err != nil {
		return err
	}
	if err := service.Uninstall(sp); err != nil {
		return err
	}
	fmt.Fprintf(out, "removed the service %s\n", service.Name)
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
	cfgPath := fs.String("config", defaultConfig(), "the configuration file")
	if err := fs.Parse(args); err != nil {
		return err
	}
	fmt.Fprintf(out, "version   %s\nconfig    %s\n", version, *cfgPath)
	cfg, err := config.Load(*cfgPath, home())
	if err != nil {
		fmt.Fprintf(out, "          %v\n", err)
	} else {
		r := cfg.Redacted()
		fmt.Fprintf(out, "spanwire  %s\ntoken     %s\nstart dir %s\ndone after %d min\n", r.URL, r.Token, r.StartDir, r.DoneAfterMinutes)
	}
	sp, err := spec(*cfgPath, cfg)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "service   %s: %s\n", service.Name, service.Status(sp))
	return nil
}

func runCmd(args []string) error {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	cfgPath := fs.String("config", defaultConfig(), "the configuration file")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := config.Load(*cfgPath, home())
	if err != nil {
		return err
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	log.Info("station starting", "version", version, "spanwire", cfg.URL, "start_dir", cfg.StartDir)
	if cfg.Unencrypted() {
		log.Warn("Spanwire is reached over plain http (--allow-http): the station token travels unencrypted on the local network; switch to https", "spanwire", cfg.URL)
	}
	sp, err := spec(*cfgPath, cfg)
	if err != nil {
		return err
	}
	return service.Run(sp, func(ctx context.Context) error { return station.Run(ctx, cfg, version, log) })
}

func snapshotCmd(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("snapshot", flag.ContinueOnError)
	cfgPath := fs.String("config", defaultConfig(), "the configuration file; without one, defaults and the flags below")
	startDir := fs.String("start-dir", "", "the start folder, when there is no configuration")
	if err := fs.Parse(args); err != nil {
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

// readToken takes the token from STATION_TOKEN, from stdin with --token -, or, with a warning, from --token itself,
// where it stays in the shell's history and shows in the process list while install runs.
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
	return "", errors.New("no token: set STATION_TOKEN, or pass --token - and paste it (get one in Spanwire: Stations, Add station)")
}

// trusted reports whether Claude Code trusts dir: ~/.claude.json records an accepted trust prompt per folder.
// Unknown means trusted, so a format change does not block installing.
func trusted(home, dir string) bool {
	data, err := os.ReadFile(filepath.Join(home, ".claude.json"))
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
