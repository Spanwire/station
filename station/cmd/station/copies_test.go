package main

import (
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/Spanwire/station/station/internal/config"
	"github.com/Spanwire/station/station/internal/wire"
)

// An administrator's file that can't be used may have been there to keep the station from removing anything.
func TestManagedWorkingCopies(t *testing.T) {
	fileSays(t, config.Managed{}, errors.New("must belong to root"))
	if cfg, err := withManaged(config.Config{}, "work"); err == nil || cfg.CopiesLimit() != wire.CopiesOff {
		t.Fatalf("%v %+v", err, cfg)
	}
	keep := wire.CopiesKeep
	fileSays(t, config.Managed{WorkingCopies: &keep}, nil)
	if cfg, err := withManaged(config.Config{}, "work"); err != nil || cfg.CopiesLimit() != keep {
		t.Fatalf("%v %+v", err, cfg)
	}
	var log strings.Builder
	logManaged("work", slog.New(slog.NewTextHandler(io.Writer(&log), nil)))
	if !strings.Contains(log.String(), "working_copies=keep") {
		t.Fatal(log.String())
	}
}
