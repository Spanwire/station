package station

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Spanwire/station/station/internal/config"
	"github.com/Spanwire/station/station/internal/renew"
	"github.com/Spanwire/station/station/internal/run"
	"github.com/Spanwire/station/station/internal/selfupdate"
	"github.com/Spanwire/station/station/internal/wire"
)

// fakeBrew is a Homebrew prefix with the station's cask in it and a brew that runs script.
func fakeBrew(t *testing.T, script string) (program string, sys selfupdate.System) {
	t.Helper()
	prefix, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	program = filepath.Join(prefix, "Caskroom", "station", "1.0.0", "station")
	for path, content := range map[string]string{program: "old", filepath.Join(prefix, "bin", "brew"): "#!/bin/sh\n" + script} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return program, selfupdate.System{GOOS: "darwin", Runner: run.Exec{}}
}

func updateParts(t *testing.T, cfg config.Config, host Host, sys selfupdate.System) *Parts {
	t.Helper()
	cfg.DataDir, cfg.ClaudeConfigDir, cfg.Claude = t.TempDir(), t.TempDir(), "/nonexistent/claude"
	p := Build(cfg, "v1.0.0")
	selfUpdate(context.Background(), cfg, host, sys, "v1.0.0", p, func() {}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	return p
}

// Asked by Spanwire, the station runs its package manager, says how it goes in its snapshot, and holds its restart
// until that is over.
func TestSelfUpdate(t *testing.T) {
	program, sys := fakeBrew(t, "")
	hold := filepath.Join(t.TempDir(), "go")
	script := "#!/bin/sh\necho \"brew $*\"\nif [ \"$1\" = upgrade ]; then while [ ! -e '" + hold + "' ]; do sleep 0.02; done; echo sta_secret0123456789; echo newer > '" + program + "'; fi\n"
	if err := os.WriteFile(filepath.Join(filepath.Dir(program), "../../../bin/brew"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	g := &renew.Gate{}
	p := updateParts(t, config.Config{Token: "sta_secret0123456789"}, Host{Gate: g, Program: program}, sys)
	st := func() wire.Station { return p.Builder.Build(context.Background(), false).Station }
	if s := st(); s.Updates == nil || *s.Updates != wire.UpdatesHomebrew || s.LastUpdate != nil {
		t.Fatalf("%+v", s)
	}
	cmd := wire.Command{ID: "c", Action: wire.ActionUpdate, Args: json.RawMessage(`{}`)}
	if r := p.Actions.Do(context.Background(), cmd); !r.OK {
		t.Fatalf("%+v", r)
	}
	if s := st(); s.LastUpdate == nil || s.LastUpdate.State != wire.UpdateRunning || s.LastUpdate.From != "v1.0.0" {
		t.Fatalf("%+v", s.LastUpdate)
	}
	if r := p.Actions.Do(context.Background(), cmd); r.OK || r.Error != selfupdate.ErrRunning.Error() {
		t.Fatalf("a second update: %+v", r)
	}
	closed := closing(t, g)
	time.Sleep(50 * time.Millisecond)
	if closed.Load() {
		t.Fatal("the station would restart in the middle of its update")
	}
	if err := os.WriteFile(hold, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the update ends", func() bool { return st().LastUpdate.State == wire.UpdateDone })
	if out := st().LastUpdate.Output; !strings.Contains(out, "brew upgrade spanwire/tap/station") || strings.Contains(out, "secret") {
		t.Fatal(out)
	}
	eventually(t, "the station may restart", closed.Load)
}

// Who can't or may not update itself says so, and refuses; a station that isn't connected says nothing.
func TestSelfUpdate_Not(t *testing.T) {
	program, sys := fakeBrew(t, "exit 9\n")
	for name, c := range map[string]struct {
		cfg     config.Config
		program string
		silent  bool
	}{
		"switched off":   {config.Config{Updates: new(bool)}, program, false},
		"not a service":  {config.Config{}, "", false},
		"by hand":        {config.Config{}, os.Args[0], false},
		"presence only":  {config.Config{Boundary: wire.PresenceOnly}, program, true},
		"boundary local": {config.Config{Boundary: wire.Local}, program, true},
	} {
		p := updateParts(t, c.cfg, Host{Program: c.program}, sys)
		s := p.Builder.Build(context.Background(), false).Station
		if (s.Updates == nil) != c.silent || s.Updates != nil && *s.Updates != wire.UpdatesNone {
			t.Errorf("%s: reports %v", name, s.Updates)
		}
		if r := p.Actions.Do(context.Background(), wire.Command{ID: "c", Action: wire.ActionUpdate}); r.OK || !strings.HasPrefix(r.Error, "refused: ") {
			t.Errorf("%s: %+v", name, r)
		}
	}
}
