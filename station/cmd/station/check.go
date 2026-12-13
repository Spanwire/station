package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"

	"github.com/Spanwire/station/station/internal/station"
)

// checkCmd runs a live check against this machine's Claude Code (#57); "clear" is the only one.
func checkCmd(args []string, out io.Writer) error {
	if len(args) == 0 || args[0] != "clear" {
		return errors.New("usage: station check clear [--name <name>] [--config <file>] [--verbose] [--no-remote-control]")
	}
	fs := flag.NewFlagSet("check clear", flag.ContinueOnError)
	name, cfgPath, resolve := instanceFlags(fs, "the configuration file")
	verbose := fs.Bool("verbose", false, "also print the driver's log, to stderr")
	noRemote := fs.Bool("no-remote-control", false, "check without Remote Control, for a Claude Code that has none")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if err := resolve(); err != nil {
		return err
	}
	cfg, err := loadInstance(*cfgPath, *name)
	if err != nil {
		return fmt.Errorf("the station's configuration: %w", err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	var log *slog.Logger
	if *verbose {
		log = slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelDebug}))
	}
	return station.CheckClear(ctx, cfg, version, out, log, !*noRemote)
}
