package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Spanwire/cli/station/internal/agent"
	"github.com/Spanwire/cli/station/internal/config"
)

// askOnTerminal asks the person at the terminal; no without one, so nothing is destroyed unasked. Tests replace it.
var askOnTerminal = func(question string) bool {
	tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return false
	}
	defer tty.Close()
	fmt.Fprintf(tty, "%s [y/N] ", question)
	line, _ := bufio.NewReader(tty).ReadString('\n')
	answer := strings.ToLower(strings.TrimSpace(line))
	return answer == "y" || answer == "yes"
}

// leftVolumes names the volumes the station's sessions leave behind when it is uninstalled, with what each holds that
// is on no remote, and removes them once the person at the terminal confirmed it. Only those of this station's
// sessions: another station of the same user has its own.
func leftVolumes(ctx context.Context, cfg config.Config, out io.Writer) error {
	registry := &agent.Registry{Path: filepath.Join(cfg.DataDir, "sessions.json")}
	entries, err := registry.Load()
	if err != nil {
		return fmt.Errorf("the sessions' containers and volumes, if any, are left: %w", err)
	}
	entries = slices.DeleteFunc(entries, func(e agent.Entry) bool { return e.Container == nil })
	if len(entries) == 0 {
		return nil
	}
	if cfg.Containers == nil {
		cfg.Containers = &config.Containers{Podman: "podman"}
	}
	p := podmanFor(cfg)
	there, err := p.Volumes(ctx)
	if err != nil {
		return fmt.Errorf("the sessions' containers and volumes are left, since Podman can't say which there are: %w", err)
	}
	var left []agent.Container
	for _, e := range entries {
		c := *e.Container
		if !slices.Contains(there, c.Name) || slices.ContainsFunc(left, func(o agent.Container) bool { return o.Name == c.Name }) {
			continue
		}
		if len(left) == 0 {
			fmt.Fprintln(out, "Sessions that ran in containers left their files in Podman volumes:")
		}
		left = append(left, c)
		if err := p.End(ctx, c); err != nil { // the services are gone; a container of theirs may not be
			return fmt.Errorf("the container %s still runs: %w", c.Name, err)
		}
		holds := "Nothing in it is missing from a remote."
		if lost := p.Unsaved(ctx, c); lost != nil {
			holds = lost.Reason
		}
		fmt.Fprintf(out, "  %s (session %s): %s\n", c.Name, e.Name, holds)
	}
	if len(left) == 0 {
		return nil
	}
	if !askOnTerminal("Remove these volumes? What they hold is gone for good.") {
		names := make([]string, len(left))
		for i, c := range left {
			names[i] = c.Name
		}
		fmt.Fprintf(out, "The volumes are kept. To remove them later: podman volume rm %s\n", strings.Join(names, " "))
		return nil
	}
	var failed []error
	for _, c := range left {
		if err := p.Destroy(ctx, c); err != nil {
			failed = append(failed, fmt.Errorf("%s is left: %w", c.Name, err))
			continue
		}
		fmt.Fprintf(out, "removed the volume %s\n", c.Name)
		for _, e := range entries {
			if e.Container.Name == c.Name {
				failed = append(failed, registry.Delete(e.SessionID))
			}
		}
	}
	return errors.Join(failed...)
}
