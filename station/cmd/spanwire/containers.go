package main

import (
	"bufio"
	"context"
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
	"text/tabwriter"
	"time"

	"github.com/Spanwire/cli/station/internal/agent"
	"github.com/Spanwire/cli/station/internal/config"
	"github.com/Spanwire/cli/station/internal/container"
	"github.com/Spanwire/cli/station/internal/run"
	"github.com/Spanwire/cli/station/internal/service"
	"github.com/Spanwire/cli/station/internal/station"
)

// containerRunner runs podman for spanwire containers, on containerHost; tests replace both.
var (
	containerRunner run.Runner = run.Exec{}
	containerHost              = container.Host{OS: runtime.GOOS, UID: os.Geteuid()}
)

// containersCmd has new driven sessions run in containers of their own, or on the machine again (ADR 0065), on this
// machine only: no command from Spanwire can (V14).
//
//	spanwire containers on [--memory 8g] [--new-token]   (the token in CLAUDE_CODE_OAUTH_TOKEN, else asked for)
//	spanwire containers off
//	spanwire containers status
func containersCmd(args []string, in *os.File, out io.Writer) error {
	if len(args) == 0 {
		return errors.New("containers needs on, off or status")
	}
	sub, args := args[0], args[1:]
	fs := flag.NewFlagSet("containers "+sub, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	name, cfgPath, resolve := instanceFlags(fs, "the configuration file")
	memory := fs.String("memory", "", "on: the most memory of one session's container, e.g. 8g (default "+container.DefaultMemory+")")
	newToken := fs.Bool("new-token", false, "on: ask for the Claude token again, in place of the one kept")
	if err := fs.Parse(args); err != nil {
		return fmt.Errorf("containers %s: %w", sub, err)
	}
	if err := resolve(); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("containers %s takes no %q", sub, fs.Arg(0))
	}
	if sub != "on" && sub != "off" && sub != "status" {
		return fmt.Errorf("containers %s: use on, off or status", sub)
	}
	if sub != "status" && inSession() {
		return errors.New("containers can't run inside a session the station started: the person at this machine runs it in a terminal of their own")
	}
	cfg, err := loadInstance(*cfgPath, *name)
	if err != nil {
		return err
	}
	if sub == "status" {
		if cfg, err = withManaged(cfg, *name); err != nil {
			fmt.Fprintln(out, "warning:", err)
		}
		return containersStatus(cfg, out)
	}
	if err := adminContainers(*name, sub == "on"); err != nil {
		return err
	}
	switch sub {
	case "off":
		return containersOff(cfg, *name, *cfgPath, out)
	}
	return containersOn(cfg, *name, *cfgPath, *memory, *newToken, in, out)
}

// containersOn checks Podman, keeps the owner's token, builds the image, and only then sets the configuration.
func containersOn(cfg config.Config, name, cfgPath, memory string, newToken bool, in *os.File, out io.Writer) error {
	set := config.Containers{Memory: memory}
	if old := cfg.Containers; old != nil && memory == "" {
		set.Memory = old.Memory
	}
	podman, err := exec.LookPath("podman")
	if err != nil {
		return errors.New("podman is not on PATH: install Podman 5 or newer (Debian: apt install podman uidmap)")
	}
	if set.Podman, err = filepath.Abs(podman); err != nil {
		return err
	}
	cfg.Containers = &set
	if err := cfg.Validate(); err != nil {
		return err
	}
	p := podmanFor(cfg)
	ctx, cancel := context.WithTimeout(context.Background(), container.BuildTimeout)
	defer cancel()
	if err := p.Check(ctx); err != nil {
		return err
	}
	if err := keepToken(cfg.DataDir, newToken, in, out); err != nil {
		return err
	}
	fmt.Fprintf(out, "Building the image sessions run, unless it is there (a few minutes the first time): %s\n", container.Image())
	if err := p.Ensure(ctx, out); err != nil {
		return err
	}
	if err := config.SetContainers(cfgPath, home(), set); err != nil {
		return err
	}
	fmt.Fprintf(out, "New driven sessions run in containers once the service %s restarts; those that began on this machine stay on it.\n", service.Name(name))
	return nil
}

func podmanFor(cfg config.Config) *container.Podman {
	p := station.Podman(cfg, slog.New(slog.DiscardHandler))
	p.Run, p.Host = containerRunner, containerHost
	return p
}

const noToken = "No Claude token is kept here: sessions started in Spanwire bring their starter's own; those started on this machine need one (containers on --new-token)."

// keepToken keeps the owner's Claude token for the sessions: the one in the environment, the one kept before, or one
// pasted at the terminal, which doesn't show it.
func keepToken(dataDir string, again bool, in *os.File, out io.Writer) error {
	if token := os.Getenv(container.TokenEnv); token != "" {
		return container.WriteToken(dataDir, strings.TrimSpace(token))
	}
	if _, err := container.ReadToken(dataDir); err == nil && !again {
		return nil
	}
	if info, err := in.Stat(); err != nil || info.Mode()&os.ModeCharDevice == 0 {
		fmt.Fprintln(out, noToken)
		return nil
	}
	fmt.Fprint(out, "Sessions started in Spanwire run on their starter's token. For sessions started on this machine (spanwire acp), run `claude setup-token` in another terminal and paste its token here (it isn't shown), or press Enter to leave it out: ")
	ctx := context.Background()
	if _, err := (run.Exec{}).Run(ctx, run.Cmd{Name: "stty", Args: []string{"-echo"}, Stdin: in}); err != nil {
		return fmt.Errorf("the terminal would show the token: %w", err)
	}
	line, err := bufio.NewReader(in).ReadString('\n')
	_, _ = (run.Exec{}).Run(ctx, run.Cmd{Name: "stty", Args: []string{"echo"}, Stdin: in})
	fmt.Fprintln(out)
	if err != nil {
		return err
	}
	if strings.TrimSpace(line) == "" {
		fmt.Fprintln(out, noToken)
		return nil
	}
	return container.WriteToken(dataDir, strings.TrimSpace(line))
}

// containersOff starts new sessions on the machine again, once the person confirmed it: it takes their boundary away.
func containersOff(cfg config.Config, name, cfgPath string, out io.Writer) error {
	if !cfg.Contains() {
		fmt.Fprintln(out, "New driven sessions run on this machine already.")
		return nil
	}
	if err := confirmAgent(name, "directly on this machine again, with your files and logins within their reach"); err != nil {
		return err
	}
	set := *cfg.Containers
	set.Off = true
	if err := config.SetContainers(cfgPath, home(), set); err != nil {
		return err
	}
	fmt.Fprintf(out, "New driven sessions run on this machine once the service %s restarts; those that began in a container stay in theirs.\n", service.Name(name))
	return nil
}

// containersStatus says where new sessions run, whether they can, and which sessions have a container.
func containersStatus(cfg config.Config, out io.Writer) error {
	entries, err := (&agent.Registry{Path: filepath.Join(cfg.DataDir, "sessions.json")}).Load()
	if err != nil {
		return err
	}
	where := "on this machine"
	if cfg.Contains() {
		where = "in containers"
	}
	fmt.Fprintf(out, "new driven sessions run %s\n", where)
	if cfg.Containers != nil {
		ctx, cancel := context.WithTimeout(context.Background(), container.CallTimeout)
		defer cancel()
		fmt.Fprintf(out, "podman  %s\nimage   %s\ntoken   %s\n", said(podmanFor(cfg).Check(ctx)), container.Image(), said(tokenErr(cfg.DataDir)))
	}
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	for _, e := range entries {
		if e.Container != nil {
			state := "running"
			if e.Stopped {
				state = "stopped"
			}
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", e.Name, e.SessionID, state, e.Created.Format(time.DateOnly), e.Container.Name)
		}
	}
	return w.Flush()
}

func tokenErr(dataDir string) error {
	_, err := container.ReadToken(dataDir)
	return err
}

func said(err error) string {
	if err != nil {
		return err.Error()
	}
	return "ok"
}
