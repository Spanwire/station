package main

import (
	"errors"
	"io"
	"log/slog"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/Spanwire/station/station/internal/config"
)

// --no-updates switches updating from Spanwire off, installing again keeps that, and =false switches it on again (ADR 0047).
func TestInstallNoUpdates(t *testing.T) {
	useFakeServices(t)
	f := newInstallFixture(t)
	for _, step := range []struct {
		flag string
		want bool
	}{{"", true}, {"--no-updates", false}, {"", false}, {"--no-updates=false", true}, {"", true}} {
		args := slices.Clone(f.args)
		if step.flag != "" {
			args = append(args, step.flag)
		}
		var out strings.Builder
		if err := install(args, &out); err != nil {
			t.Fatal(err)
		}
		cfg, err := config.Load(f.cfgPath, os.Getenv("HOME"))
		if err != nil || cfg.UpdatesItself() != step.want {
			t.Fatalf("%q: %v %v, want %v\n%s", step.flag, cfg.UpdatesItself(), err, step.want, out.String())
		}
	}
}

// An administrator's file that can't be used may have been there to switch updating off.
func TestManagedUpdates(t *testing.T) {
	fileSays(t, config.Managed{}, errors.New("must belong to root"))
	if cfg, err := withManaged(config.Config{}, "work"); err == nil || cfg.UpdatesItself() {
		t.Fatalf("%v %+v", err, cfg)
	}
	fileSays(t, config.Managed{Updates: new(bool)}, nil)
	if cfg, err := withManaged(config.Config{}, "work"); err != nil || cfg.UpdatesItself() {
		t.Fatalf("%v %+v", err, cfg)
	}
	var log strings.Builder
	logManaged("work", slog.New(slog.NewTextHandler(io.Writer(&log), nil)))
	if !strings.Contains(log.String(), "updates=false") {
		t.Fatal(log.String())
	}
}
