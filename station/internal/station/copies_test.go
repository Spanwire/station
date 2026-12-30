package station

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/Spanwire/station/station/internal/claude"
	"github.com/Spanwire/station/station/internal/config"
	"github.com/Spanwire/station/station/internal/copies"
	"github.com/Spanwire/station/station/internal/driver"
	"github.com/Spanwire/station/station/internal/hub"
	"github.com/Spanwire/station/station/internal/wire"
)

const stopped = "d1228030-0bba-43b2-b263-4ed5e947cc88"

// A stopped background session's clone, found in its transcript, is told to Spanwire as waiting; once Spanwire says the
// session is finished, and the setting is clean, it goes and the snapshot says so.
func TestAFinishedSessionsCloneIsClearedAway(t *testing.T) {
	grace := copies.Grace
	copies.Grace = 0
	t.Cleanup(func() { copies.Grace = grace })
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root, bin := filepath.Join(base, "work"), filepath.Join(base, "claude")
	start := filepath.Join(root, "start")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	from := time.Now().Add(-time.Second)
	out, err := exec.Command("sh", "-ec", `mkdir -p "$1/start" && cd "$1" && git init -q ../seed && git -C ../seed -c user.name=T -c user.email=t@example.com commit -q --allow-empty -m one &&
		git clone -q --bare ../seed ../app.git && git clone -q ../app.git app`, "sh", root).CombinedOutput()
	if err != nil {
		t.Fatalf("%v %s", err, out)
	}
	agents := `[{"id":"d1228030","cwd":"` + start + `","kind":"background","startedAt":1796216975291,"sessionId":"` + stopped + `","name":"old","state":"done"}]`
	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho '"+agents+"'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{Token: "sta_x", DataDir: shortDir(t), ClaudeConfigDir: filepath.Join(base, "conf"), Claude: bin, StartDir: start, Roots: []string{root}, Home: base}
	transcript := claude.TranscriptPath(cfg.ClaudeConfigDir, start, stopped)
	stamp := func(at time.Time) string { return at.UTC().Format("2006-01-02T15:04:05.000Z") }
	lines := fmt.Sprintf(`{"type":"user","timestamp":"%[1]s","message":{"content":"go"}}
{"type":"assistant","timestamp":"%[1]s","cwd":"%[2]s","message":{"content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"git clone -q ../app.git app"}}]}}
{"type":"user","timestamp":"%[3]s","message":{"content":[{"type":"tool_result","tool_use_id":"t1","content":"ok"}]}}
`, stamp(from), root, stamp(time.Now()))
	if err := os.MkdirAll(filepath.Dir(transcript), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(transcript, []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.DiscardHandler)
	p := Build(cfg, "v1")
	var d *driver.Driver
	k := keepCopies(cfg, Host{}, func() *driver.Driver { return d }, p, func() {}, log)
	d = Driver(context.Background(), cfg, "v1", &hub.Client{}, func() {}, nil, nil, nil, Folders{}, nil, nil, log)
	p.Builder.Driven, p.Actions.Driven = d, d
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go k.Run(ctx)

	seen := func() *wire.CleanUp { return p.Builder.Build(ctx, true).Station.CleanUp }
	if c := seen(); c == nil || !slices.Equal(c.Waiting, []string{stopped}) {
		t.Fatalf("%+v", c)
	}
	for action, args := range map[string]string{wire.ActionSettings: `{"workingCopies":"clean"}`, wire.ActionFinished: `{"sessions":["` + stopped + `"]}`} {
		if r := p.Actions.Do(ctx, wire.Command{ID: action, Action: action, Args: json.RawMessage(args)}); !r.OK {
			t.Fatalf("%s: %+v", action, r)
		}
	}
	app := filepath.Join(root, "app")
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if c := seen(); c.Last != nil && len(c.Last.Removed) == 1 && c.Last.Removed[0].Path == app {
			break
		} else if time.Now().After(end) {
			t.Fatalf("%+v", c)
		}
	}
	if _, err := os.Stat(app); !os.IsNotExist(err) {
		t.Errorf("it is still there: %v", err)
	}
}

func TestOnlyAConnectedStationFollowsCopies(t *testing.T) {
	for _, b := range []wire.Boundary{wire.PresenceOnly, wire.Local} {
		p := Build(config.Config{Boundary: b}, "v1")
		if k := keepCopies(config.Config{Boundary: b}, Host{}, nil, p, nil, slog.New(slog.DiscardHandler)); k != nil || p.Actions.Finished != nil || p.Builder.Copies != nil {
			t.Errorf("%s: it does", b)
		}
	}
}
